import BeautifulUI
import SwiftUI

/// Value route pushing `AssistantProfileView` in `AssistantView`'s classic (non-shell) navigation stack.
struct AssistantProfileRootRoute: Hashable, Sendable {}

/// Value routes pushed from `AssistantProfileView` (Settings › Assistant and Persona › Profile), avoiding
/// closure-based `NavigationLink` / `.navigationDestination(item:)` state loops in iOS 27.2 `List` coordinators.
enum AssistantProfileRoute: String, Hashable, CaseIterable, Sendable {
    case routines
    case runs
    case taskTrust
    case standing
    case watches
    case agentFollowUp
    case notes
    case memory
    case places
    case prompts
    case replySpeech
    case ownerApproval
    case skills
    #if os(iOS)
    case avatar
    case defaultPermissions
    case computers
    case channels
    case mail
    case preferences
    #endif

    /// Maps a `-openAssistantPage <name>` DEBUG launch argument to its subpage route, or `nil` for top-level
    /// destinations handled outside `AssistantProfileView`.
    init?(debugPage: String) {
        if ["profile", "assistant", "avatars", "promptsEntry", "knowledge", "todos", "health", "space-new"].contains(debugPage)
            || debugPage.hasPrefix("space:") {
            return nil
        }
        switch debugPage {
        case "routines", "routine", "newRoutine", "followups", "followup", "intervalTask", "cronTask", "bypassTask":
            self = .routines
        case "runs":
            self = .runs
        case "taskTrust":
            self = .taskTrust
        case "standing":
            self = .standing
        case "watches", "watchDelete":
            self = .watches
        case "agentFollowUp":
            self = .agentFollowUp
        case "memory", "memoryFile", "memoryEdit":
            self = .memory
        case "places", "place", "newPlace":
            self = .places
        case "prompts", "prompt", "newPrompt":
            self = .prompts
        #if os(iOS)
        case "preferences":
            self = .preferences
        case "defaultPermissions":
            self = .defaultPermissions
        #endif
        case "replySpeech":
            self = .replySpeech
        case "ownerApproval":
            self = .ownerApproval
        case "skills":
            self = .skills
        default:
            self = .notes
        }
    }

    /// Type-erased destination keeps the navigation stack frame independent of its subpages.
    @MainActor var destination: AnyView {
        #if os(iOS)
        if let navigationPage { return AnyView(page.dismissedWhenHidden(navigationPage)) }
        #endif
        return page
    }

    @MainActor private var page: AnyView {
        switch self {
        case .routines: AnyView(AssistantRoutinesView())
        case .runs: AnyView(AssistantRunsView())
        case .taskTrust: AnyView(TaskTrustView())
        case .standing: AnyView(StandingAuthorizationsView())
        case .watches: AnyView(AssistantWatchesView())
        case .agentFollowUp: AnyView(AgentFollowUpView())
        case .notes: AnyView(AssistantNotesView())
        case .memory: AnyView(AssistantMemoryView())
        case .places: AnyView(SavedPlacesView())
        case .prompts: AnyView(SavedPromptsView())
        case .replySpeech:
            #if os(iOS)
            AnyView(ReplySpeechSettings())
            #else
            AnyView(EmptyView())
            #endif
        case .ownerApproval: AnyView(OwnerApprovalSettingsView())
        case .skills: AnyView(SkillsPage())
        #if os(iOS)
        case .avatar: AnyView(PersonaSettingsPage())
        case .defaultPermissions: AnyView(DefaultPermissionsView())
        case .computers: AnyView(MachinesView(settingsScope: true))
        case .channels: AnyView(ChannelsView())
        case .mail: AnyView(MailSettingsGate { MailAccountsView(inSheet: false) })
        case .preferences: AnyView(AssistantProfilePreferences())
        #endif
        }
    }
}

#if !os(iOS)
/// Persona's profile, opened from its avatar on the Persona tab (and from Settings › Assistant): who it is and where it runs, what
/// it will do on its own next, and everything that shapes it — its scheduled tasks, the history of runs, what it
/// remembers, what it is told about the user, and its launcher.
struct AssistantProfileView: View {
    @Environment(AppModel.self) private var model
    @State private var savingRelayReplies = false
    @State private var savingFollowUpBehavior = false
    @State private var tasks: [APIClient.ScheduledTask]?
    @State private var runs: [APIClient.ScheduleRun]?
    @State private var memoryCount: Int?
    @State private var placeCount: Int?
    /// How many standing authorizations the current assistant has (#7002); nil until read, or when this device can't.
    @State private var standingCount: Int?
    /// The rename sheet (the assistant's own name, #6401).
    @State private var renaming = false
    @State private var newName = ""
    @State private var renameError: String?

    /// The assistant's name shown across the app: the current manager's when the hub has a roster, else the look's own.
    private var displayName: String { model.assistantShownName }
    /// A hub with a roster lets the assistant be renamed; an older hub is read-only.
    private var canRename: Bool { model.currentAssistant != nil }

    private var machineID: String { model.assistantConfig?.machineID ?? model.hubMachineID }
    private var assistantCwd: String {
        if let cwd = model.assistantConfig?.cwd, !cwd.isEmpty { return cwd }
        return "~/.persona/assistant"
    }
    private var machineName: String { model.machine(model.hubRef(machineID))?.name ?? machineID }

    /// The machines the hub connects to, by name ("Server, Laptop…"), from the hub's own list.
    private var machinesLine: String {
        let names = model.machines.map(\.name)
        let list = names.joined(separator: String(localized: "、", comment: "Separator between machine names"))
        return names.isEmpty ? String(localized: "Computers connected to the hub (SSH)") : String(localized: "\(list) (SSH)")
    }

    var body: some View {
        Group { if AppStyle.current.usesBeautifulUI { cards } else { list } }
        // Keep both style trees out of every page modifier's opaque type (`MainPagesStackTests`, #10288).
        .stackSegment()
        .pageTitle("Persona")
        .navigationBarTitleDisplayMode(.inline)
        .task { await load() }
        .refreshable { await load() }
        .alert(String(localized: "Change the assistant's name"), isPresented: $renaming) {
            TextField(String(localized: "Name your assistant"), text: $newName)
                .onChange(of: newName) { renameError = nil }
            Button(String(localized: "Cancel"), role: .cancel) {}
            Button(String(localized: "Save")) { Task { await saveName() } }
                .disabled(!ManagersText.validName(newName) || newName.trimmingCharacters(in: .whitespacesAndNewlines) == displayName)
        } message: {
            if let renameError { Text(renameError) }
        }
    }

    @ViewBuilder private var list: some View {
        #if DEBUG
        if UserDefaults.standard.string(forKey: "openAssistantPage") == "promptsEntry" {
            ScrollViewReader { proxy in
                listContent
                    .task { // `-openAssistantPage promptsEntry`: scrolled to In Chats, for screenshots of the Saved Prompts row
                        try? await Task.sleep(for: .seconds(2))
                        proxy.scrollTo("assistant-in-chats", anchor: .center)
                    }
            }
        } else {
            listContent
        }
        #else
        listContent
        #endif
    }

    private var listContent: some View {
        List {
            Section { header }
                .listRowBackground(Color.clear)
                .listRowInsets(EdgeInsets())
            if !upcoming.isEmpty {
                Section {
                    ForEach(upcoming) { u in AssistantUpcomingRow(item: u) }
                } header: {
                    Text("Up Next")
                }
            }
            Section {
                NavigationLink(value: AssistantProfileRoute.routines) {
                    row("Scheduled Tasks", "alarm", detail: tasks.map { t in
                        let on = t.filter(\.enabled).count
                        return on == 0 ? String(localized: "Off [Assistant Profile View 3cffa9]") : String(localized: "\(on) on [Assistant Profile View cfee38]")
                    })
                }
                NavigationLink(value: AssistantProfileRoute.runs) {
                    row("Run History", Theme.Icon.recent, detail: runs.flatMap(\.first).map { AssistantRunText.statusWord($0) + " · " + WhenText.text(of: $0.at) })
                }
                NavigationLink(value: AssistantProfileRoute.taskTrust) { row("Auto-Start Tasks", Theme.Icon.taskTrust, detail: nil) }
                NavigationLink(value: AssistantProfileRoute.standing) {
                    row("Standing Authorizations", Theme.Icon.standingAuthorization, detail: standingDetail)
                }
                .accessibilityIdentifier("assistant-standing-authorizations")
                NavigationLink(value: AssistantProfileRoute.watches) { row("Watching for You", Theme.Icon.watching, detail: nil) }
                    .accessibilityIdentifier("assistant-watches")
                if AgentFollowUpModel.offered(model.assistantConfig) {
                    NavigationLink(value: AssistantProfileRoute.agentFollowUp) { row("Agent Follow-Up", Theme.Icon.supervised, detail: nil) }
                        .accessibilityIdentifier("assistant-agent-follow-up")
                }
            } header: {
                Text("On Its Own")
            } footer: {
                Text("Starts work on schedule, follows up on what it promised you, and notifies your phone when it's done. Say “Give me a morning briefing every day at 9” or “Remind me in an hour” in a chat to add one here.")
            }
            Section {
                NavigationLink(value: AssistantProfileRoute.notes) {
                    row("About Me", "person.text.rectangle", detail: nil)
                }
                NavigationLink(value: AssistantProfileRoute.memory) {
                    row("Memory [Assistant Profile View 7a6335]", "brain", detail: memoryCount.flatMap { $0 > 0 ? String(localized: "\($0) items [Assistant Profile View 29b8db]", comment: "Memory count") : nil })
                }
                NavigationLink(value: AssistantProfileRoute.places) {
                    row("Saved Places", Theme.Icon.place, detail: placesDetail)
                }
            } header: {
                Text("Knowing You")
            } footer: {
                Text("“About Me” is what you tell Persona; “Memory” is what it notes down on its own in chats. You can edit both.")
            }
            Section {
                NavigationLink(value: AssistantProfileRoute.prompts) {
                    row("Saved Prompts", Theme.Icon.quickCommands, detail: savedPromptsDetail)
                }
                .accessibilityIdentifier("assistant-saved-prompts")
            } header: {
                Text("In Chats")
            } footer: {
                Text(Self.savedPromptsFooter)
            }
            .id("assistant-in-chats")
            if let quiet = quietTasks {
                Section {
                    Toggle(isOn: quiet) {
                        Label(Self.quietTitle, systemImage: Theme.Icon.notifications).lineLimit(1)
                    }
                    .accessibilityIdentifier("assistant-main-tasks-quiet")
                } header: {
                    Text("Task Notifications")
                } footer: {
                    Text(Self.quietFooter)
                }
            }
            if let folded = backgroundFolded {
                Section {
                    Toggle(isOn: folded) {
                        Label(Self.foldTitle, systemImage: Theme.Icon.collapseAll).lineLimit(1)
                    }
                    .accessibilityIdentifier("assistant-main-background-folded")
                } footer: {
                    Text(Self.foldFooter)
                }
            }
            if let followUp = followUpBehavior {
                Section {
                    Picker(selection: followUp) {
                        Text(Self.followUpQueueLabel).lineLimit(1).tag(false)
                        Text(Self.followUpImmediateLabel).lineLimit(1).tag(true)
                    } label: {
                        Label(Self.followUpTitle, systemImage: Theme.Icon.reported).lineLimit(1)
                    }
                    .pickerStyle(.menu)
                    .disabled(savingFollowUpBehavior)
                    .accessibilityIdentifier("assistant-follow-up-behavior")
                } footer: {
                    Text(Self.followUpFooter)
                }
            }
            if let relay = routineRelayReplies {
                Section {
                    Toggle(isOn: relay) { Label(Self.relayTitle, systemImage: Theme.Icon.collapseAll) }
                        .disabled(savingRelayReplies)
                        .accessibilityIdentifier("assistant-fold-routine-relays")
                } footer: { Text(Self.relayFooter) }
            }
            if let recent = recentTaskChats {
                Section {
                    Toggle(isOn: recent) {
                        Label(Self.recentTitle, systemImage: Theme.Icon.schedule).lineLimit(1)
                    }
                    .accessibilityIdentifier("assistant-recent-task-chats")
                } header: {
                    Text(Self.recentHeading)
                } footer: {
                    Text(Self.recentFooter)
                }
            }
            if ownerApprovalOffered {
                Section {
                    NavigationLink(value: AssistantProfileRoute.ownerApproval) {
                        row("Exact Approval Replies", Theme.Icon.standingAuthorization, detail: nil)
                    }
                    .accessibilityIdentifier("assistant-owner-approval-settings")
                } footer: {
                    Text("Approve one displayed batch with an exact reply. No standing permission.")
                }
            }
            if let dashboards {
                Section {
                    // Wraps rather than truncates: the Japanese and English names are long, and this is a label, not a button.
                    Toggle(isOn: dashboards) {
                        Label(DashboardsUI.switchTitle, systemImage: Theme.Icon.pluginChart)
                    }
                    .accessibilityIdentifier("assistant-dashboards")
                } footer: {
                    Text(DashboardsUI.switchFooter)
                }
            }
            Section {
                NavigationLink(value: AssistantProfileRoute.skills) { row("Skills", Theme.Icon.skills, detail: nil) }
                LabeledContent("Runs On", value: machineName)
                LabeledContent("Working Directory", value: assistantCwd)
            } header: {
                Text("Settings")
            } footer: {
                Text("Each chat runs in the background in this directory on \(machineName) — not as a terminal session you can take over. Transcripts and memory stay on that machine; About Me, scheduled tasks and settings live on the Persona server. Choose the model under Settings › Models › Main Chat. You can change it for a single chat from that chat's menu.")
            }
            Section {
                Label(machinesLine, systemImage: Theme.Icon.machines)
                Label("Agents on your computers: see status, read chats, send messages, start new ones", systemImage: "rectangle.stack.badge.person.crop")
                Label("Lark: messages, calendar, docs, meeting notes, tasks, mail", systemImage: "building.2")
                Label("iPhone: contacts, calendar, reminders, location, health, photos", systemImage: Theme.Icon.phone)
                Label("All the mail accounts you've added", systemImage: Theme.Icon.mail)
                Label(Self.reachApprovalLine, systemImage: Theme.Icon.notifications)
            } header: {
                Text("Has Access To")
            } footer: {
                Text(Self.reachApprovalFooter)
            }
        }
        .themedPage()
    }

    /// The BeautifulUI style: its list cards, a heading over each and a note under it.
    private var cards: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.xl) {
                header
                if !upcoming.isEmpty {
                    BUIListSection(String(localized: "Up Next")) {
                        ForEach(upcoming) { u in AssistantUpcomingRow(item: u) }
                    }
                }
                BUIListSection(String(localized: "On Its Own"), footer: String(localized: "Starts work on schedule, follows up on what it promised you, and notifies your phone when it's done. Say “Give me a morning briefing every day at 9” or “Remind me in an hour” in a chat to add one here.")) {
                    NavigationLink(value: AssistantProfileRoute.routines) {
                        buiRow("Scheduled Tasks", Theme.Icon.schedule, detail: tasks.map { t in
                            let on = t.filter(\.enabled).count
                            return on == 0 ? String(localized: "Off [Assistant Profile View 3cffa9]") : String(localized: "\(on) on [Assistant Profile View cfee38]")
                        })
                    }
                    NavigationLink(value: AssistantProfileRoute.runs) {
                        buiRow("Run History", Theme.Icon.recent, detail: runs.flatMap(\.first).map { AssistantRunText.statusWord($0) + " · " + WhenText.text(of: $0.at) })
                    }
                    NavigationLink(value: AssistantProfileRoute.taskTrust) { buiRow("Auto-Start Tasks", Theme.Icon.taskTrust, detail: nil) }
                    NavigationLink(value: AssistantProfileRoute.standing) {
                        buiRow("Standing Authorizations", Theme.Icon.standingAuthorization, detail: standingDetail)
                    }
                    .accessibilityIdentifier("assistant-standing-authorizations")
                    NavigationLink(value: AssistantProfileRoute.watches) { buiRow("Watching for You", Theme.Icon.watching, detail: nil) }
                        .accessibilityIdentifier("assistant-watches")
                    if AgentFollowUpModel.offered(model.assistantConfig) {
                        NavigationLink(value: AssistantProfileRoute.agentFollowUp) { buiRow("Agent Follow-Up", Theme.Icon.supervised, detail: nil) }
                            .accessibilityIdentifier("assistant-agent-follow-up")
                    }
                }
                BUIListSection(String(localized: "Knowing You"), footer: String(localized: "“About Me” is what you tell Persona; “Memory” is what it notes down on its own in chats. You can edit both.")) {
                    NavigationLink(value: AssistantProfileRoute.notes) {
                        buiRow("About Me", "person.text.rectangle", detail: nil)
                    }
                    NavigationLink(value: AssistantProfileRoute.memory) {
                        buiRow("Memory [Assistant Profile View 7a6335]", "brain", detail: memoryCount.flatMap { $0 > 0 ? String(localized: "\($0) items [Assistant Profile View 29b8db]", comment: "Memory count") : nil })
                    }
                    NavigationLink(value: AssistantProfileRoute.places) {
                        buiRow("Saved Places", Theme.Icon.place, detail: placesDetail)
                    }
                }
                BUIListSection(String(localized: "In Chats"), footer: Self.savedPromptsFooter) {
                    NavigationLink(value: AssistantProfileRoute.prompts) {
                        buiRow("Saved Prompts", Theme.Icon.quickCommands, detail: savedPromptsDetail)
                    }
                    .accessibilityIdentifier("assistant-saved-prompts")
                }
                if let quiet = quietTasks {
                    BUIListSection(String(localized: "Task Notifications"), footer: Self.quietFooter) {
                        BUIListRow(Self.quietTitle) { IconTile(Theme.Icon.notifications, tint: Theme.accent) } trailing: {
                            Toggle(Self.quietTitle, isOn: quiet).labelsHidden()
                                .accessibilityIdentifier("assistant-main-tasks-quiet")
                        }
                    }
                }
                if let folded = backgroundFolded {
                    BUIListSection(footer: Self.foldFooter) {
                        BUIListRow(Self.foldTitle) { IconTile(Theme.Icon.collapseAll, tint: Theme.accent) } trailing: {
                            Toggle(Self.foldTitle, isOn: folded).labelsHidden()
                                .accessibilityIdentifier("assistant-main-background-folded")
                        }
                    }
                }
                if let followUp = followUpBehavior {
                    BUIListSection(footer: Self.followUpFooter) {
                        BUIListRow(Self.followUpTitle) { IconTile(Theme.Icon.reported, tint: Theme.accent) } trailing: {
                            Picker(Self.followUpTitle, selection: followUp) {
                                Text(Self.followUpQueueLabel).lineLimit(1).tag(false)
                                Text(Self.followUpImmediateLabel).lineLimit(1).tag(true)
                            }
                            .labelsHidden()
                            .pickerStyle(.menu)
                            .disabled(savingFollowUpBehavior)
                            .accessibilityIdentifier("assistant-follow-up-behavior")
                        }
                    }
                }
                if let relay = routineRelayReplies {
                    BUIListSection(footer: Self.relayFooter) {
                        BUIListRow(Self.relayTitle) { IconTile(Theme.Icon.collapseAll, tint: Theme.accent) } trailing: {
                            Toggle(Self.relayTitle, isOn: relay).labelsHidden().disabled(savingRelayReplies)
                                .accessibilityIdentifier("assistant-fold-routine-relays")
                        }
                    }
                }
                if let recent = recentTaskChats {
                    BUIListSection(Self.recentHeading, footer: Self.recentFooter) {
                        BUIListRow(Self.recentTitle) { IconTile(Theme.Icon.schedule, tint: Theme.accent) } trailing: {
                            Toggle(Self.recentTitle, isOn: recent).labelsHidden()
                                .accessibilityIdentifier("assistant-recent-task-chats")
                        }
                    }
                }
                if ownerApprovalOffered {
                    BUIListSection(String(localized: "Exact Approval Replies")) {
                        NavigationLink(value: AssistantProfileRoute.ownerApproval) {
                            buiRow("Exact Approval Replies", Theme.Icon.standingAuthorization, detail: nil)
                        }
                        .accessibilityIdentifier("assistant-owner-approval-settings")
                    }
                }
                if let dashboards {
                    BUIListSection(footer: DashboardsUI.switchFooter) {
                        BUIListRow(DashboardsUI.switchTitle) { IconTile(Theme.Icon.pluginChart, tint: Theme.accent) } trailing: {
                            Toggle(DashboardsUI.switchTitle, isOn: dashboards).labelsHidden()
                                .accessibilityIdentifier("assistant-dashboards")
                        }
                    }
                }
                BUIListSection(String(localized: "Settings"), footer: String(localized: "Each chat runs in the background in this directory on \(machineName) — not as a terminal session you can take over. Transcripts and memory stay on that machine; About Me, scheduled tasks and settings live on the Persona server. Choose the model under Settings › Models › Main Chat. You can change it for a single chat from that chat's menu.")) {
                    NavigationLink(value: AssistantProfileRoute.skills) { buiRow("Skills", Theme.Icon.skills, detail: nil) }
                    BUIListRow(String(localized: "Runs On"), value: machineName)
                    BUIListRow(String(localized: "Working Directory"), value: assistantCwd)
                }
                BUIListSection(String(localized: "Has Access To"), footer: Self.reachApprovalFooter) {
                    buiReach(machinesLine, Theme.Icon.machines)
                    buiReach(String(localized: "Agents on your computers: see status, read chats, send messages, start new ones"), "rectangle.stack.badge.person.crop")
                    buiReach(String(localized: "Lark: messages, calendar, docs, meeting notes, tasks, mail"), "building.2")
                    buiReach(String(localized: "iPhone: contacts, calendar, reminders, location, health, photos"), Theme.Icon.phone)
                    buiReach(String(localized: "All the mail accounts you've added"), Theme.Icon.mail)
                    buiReach(Self.reachApprovalLine, Theme.Icon.notifications)
                }
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.bottom, Theme.Space.xxl)
        }
        .themedGroupedPage()
    }


    private var header: some View {
        VStack(spacing: Theme.Space.m) {
            PersonaAvatar(size: 88, working: working)
                .shadow(color: Theme.persona.opacity(0.3), radius: 16, y: 6)
            HStack(spacing: Theme.Space.xs) {
                Text(displayName).font(Theme.Font.display).fontDesign(.rounded).lineLimit(1).minimumScaleFactor(0.7)
                if canRename {
                    Button {
                        newName = displayName
                        renameError = nil
                        renaming = true
                    } label: {
                        ThemedIcon(Theme.Icon.edit)
                            .font(Theme.Font.heading)
                            .foregroundStyle(.secondary)
                            .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                            .contentShape(.circle)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(String(localized: "Edit name"))
                    .accessibilityIdentifier("assistant-rename")
                }
            }
            Text("Your personal assistant · on \(machineName)")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .lineLimit(1)
            HStack(spacing: Theme.Space.s) {
                let online = model.machine(model.hubRef(machineID))?.online ?? false
                Chip(text: online ? String(localized: "Online") : String(localized: "Offline [Machine Entity be1b4f]"), symbol: online ? Theme.Icon.successFilled : "moon.zzz", look: online ? .tint(Theme.positive) : .neutral)
                if working { Chip(text: StateName.working.text, symbol: Theme.Icon.more, look: .tint(Theme.accent)) }
                if let next = upcoming.first {
                    Chip(text: String(localized: "Next \(AssistantScheduleText.moment(next.at)) [Assistant Profile View 6f07f2]"), symbol: Theme.Icon.schedule)
                }
            }
        }
        .frame(maxWidth: .infinity)
        // Room above for the face's glow (radius 16): the list row clips what sticks out, as a hard square edge.
        .modifier(HeaderRoom())
    }

    /// The header's room: in the BeautifulUI style on the token grid, in every other style what it always had.
    private struct HeaderRoom: ViewModifier {
        @ViewBuilder func body(content: Content) -> some View {
            if AppStyle.current.usesBeautifulUI {
                content.padding(.top, Theme.Space.xl)
            } else {
                content.padding(.top, 28).padding(.bottom, Theme.Space.m)
            }
        }
    }

    /// Any assistant conversation running a turn right now.
    private var working: Bool {
        (model.sessionsByMachine[model.hubRef(machineID)] ?? []).contains { $0.assistant && $0.state == .working }
    }

    /// Tasks sent from the main chat notify only in the main chat (#1731); nil (no switch) from a hub without the setting.
    private var quietTasks: Binding<Bool>? {
        guard let on = model.assistantConfig?.mainTasksQuiet else { return nil }
        return Binding(get: { on }, set: { v in Task { await model.setMainTasksQuiet(v) } })
    }
    private static let quietTitle = String(localized: "Notify Only in Main Chat")
    private static let quietFooter = String(localized: "Tasks started from the main chat stay out of the Dynamic Island, notifications, and badges. Persona tells you in the main chat when they finish, need your answer, or fail. Only affects tasks started from now on.")

    /// The main conversation and the leader conversations fold their background rounds (docs/apple/ios.md
    /// "Background rounds", #6595); nil (no switch) from a hub without the setting.
    private var backgroundFolded: Binding<Bool>? {
        guard model.assistantConfig?.mainBackgroundFolded != nil else { return nil }
        return Binding(get: { model.mainBackgroundFolded }, set: { v in Task { await model.setMainBackgroundFolded(v) } })
    }
    /// Follow-ups in Assistant and Agents. Hidden when the hub omits the preference.
    private var followUpBehavior: Binding<Bool>? {
        guard let on = model.assistantConfig?.interjectBackground else { return nil }
        return Binding(get: { model.assistantConfig?.interjectBackground ?? on }, set: { value in
            guard !savingFollowUpBehavior, value != (model.assistantConfig?.interjectBackground ?? on) else { return }
            savingFollowUpBehavior = true
            Task {
                await model.setInterjectBackground(value)
                savingFollowUpBehavior = false
            }
        })
    }
    private static let followUpTitle = String(localized: "While Replying")
    private static let followUpQueueLabel = String(localized: "Queue (Default)")
    private static let followUpImmediateLabel = String(localized: "Steer")
    private static let followUpFooter = String(localized: "Applies to Assistant and coding Agents. Queue waits for the current reply to finish. Steer guides the reply right away when supported, or stops it and sends your message. Messages wait while a question or approval is pending.")
    private var routineRelayReplies: Binding<Bool>? {
        guard let current = model.assistantConfig?.foldRoutineRelayReplies else { return nil }
        return Binding(get: { current }, set: { value in
            guard !savingRelayReplies else { return }
            savingRelayReplies = true
            Task { await model.setRoutineRelayReplies(value); savingRelayReplies = false }
        })
    }
    private static let relayTitle = String(localized: "Fold routine replies from other chats")
    private static let relayFooter = String(localized: "When background rounds are folded, routine replies from other chats stay in an expandable row in the main chat and skip the finished notification. Questions and replies marked for you still appear.")
    private static let foldTitle = String(localized: "Fold background rounds")
    private static let foldFooter = String(localized: "Rounds that another conversation, a scheduled task or a follow-up started in the main chat or a leader conversation show as one line you can open. Rounds that ask or tell you something stay shown.")

    /// The sidebar's Recent lists the scheduled tasks' chats too (#8324), one value for all of the user's devices; nil
    /// (no switch) from a hub without the setting. All Chats' menu has the same switch (`AutoConversationsView`).
    private var recentTaskChats: Binding<Bool>? {
        guard let on = model.assistantConfig?.recentTaskChats else { return nil }
        return Binding(get: { on }, set: { v in Task { await model.setRecentTaskChats(v) } })
    }
    static let recentHeading = String(localized: "Sidebar's Recent")
    static let recentTitle = String(localized: "Show Scheduled Task Chats")
    private static let recentFooter = String(localized: "Chats your scheduled tasks and the background supervisor start also appear in the sidebar's Recent, by time. All your devices follow.")

    /// An older hub omits all three fields, so it gets no new settings entry or local-only switch.
    private var ownerApprovalOffered: Bool {
        model.assistantConfig?.ownerReplyApproval != nil && model.assistantConfig?.persistentOwnerActionCards != nil &&
            model.assistantConfig?.ownerReplyApprovalPhrases != nil
    }

    /// Let Persona make dashboards (#15017); nil (no switch) without the hub's `assistant_pages`, with another assistant
    /// shown (only the default one has Dashboards), or before the settings are read. An absent value is off.
    private var dashboards: Binding<Bool>? {
        guard model.dashboardsOffered, let config = model.assistantConfig else { return nil }
        let on = config.dashboards ?? false
        return Binding(get: { on }, set: { v in Task { await model.setDashboards(v) } })
    }

    // Where Persona asks before acting on your behalf: on the phone, where its push goes too (#4068).
    private static let reachApprovalLine = String(localized: "Ask you and notify you on your phone")
    private static let reachApprovalFooter = String(localized: "Anything that acts on your behalf, like sending Lark messages, sending email, or creating events, asks you on your phone first.")

    private var upcoming: [AssistantUpcoming] {
        AssistantUpcoming.merge(tasks ?? []).prefix(3).map { $0 }
    }

    /// Saved prompts (#9436): how many, once the list is read; nothing on an assistant without them.
    private var savedPromptsDetail: String? {
        let store = SavedPromptStore.shared
        guard store.loaded, store.supported, !store.prompts.isEmpty else { return nil }
        return String(localized: "\(store.prompts.count) saved", comment: "Saved prompts count on Assistant Profile")
    }

    static let savedPromptsFooter = String(localized: "Your own / prompts: the instructions you send again and again. Type / in any chat to use one.")

    private func row(_ title: LocalizedStringResource, _ symbol: String, detail: String?) -> some View {
        LabeledContent {
            if let detail { Text(detail).lineLimit(1) }
        } label: {
            Label(String(localized: title), systemImage: symbol).lineLimit(1)
        }
    }

    /// The BeautifulUI style's row that opens a page: its mark, its name, what is there now.
    private func buiRow(_ title: LocalizedStringResource, _ symbol: String, detail: String?) -> some View {
        BUIListRow(String(localized: title), value: detail, accessory: .disclosure) { IconTile(symbol, tint: Theme.accent) }
    }

    /// The BeautifulUI style's row for what Persona can reach.
    private func buiReach(_ text: String, _ symbol: String) -> some View {
        BUIListRow(text) { IconTile(symbol, tint: Theme.Hue.gray) }
    }

    /// Reloaded each time the page shows (coming back from a sub-page included).
    private func load() async {
        guard let api = model.api else { return }
        async let r = try? await api.scheduledTasks()
        async let h = try? await api.scheduleRuns()
        async let m = try? api.assistantMemory()
        async let p = try? api.savedPlaces()
        async let s = try? await api.standingAuthorizations()
        // The switch shows once the hub says it has the setting (#1731): a hub updated since the app read it, too.
        let held = model.assistantConfig
        if held?.mainTasksQuiet == nil || held?.mainBackgroundFolded == nil || held?.foldRoutineRelayReplies == nil || held?.mainSupervisesOwnTasks == nil || held?.recentTaskChats == nil ||
            held?.ownerReplyApproval == nil || held?.persistentOwnerActionCards == nil || held?.ownerReplyApprovalPhrases == nil ||
            held?.orchestrationPolicy == nil || held?.interjectBackground == nil {
            await model.refreshAssistant()
        }
        tasks = await r
        runs = await h
        if let files = await m { memoryCount = files.filter { $0.name != AssistantMemoryEntry.index }.count }
        placeCount = (await p)?.count
        standingCount = (await s)?.authorizations.count
    }

    /// Standing Authorizations' row detail: how many there are, nothing when none.
    private var standingDetail: String? {
        standingCount.flatMap { $0 > 0 ? $0.formatted() : nil }
    }

    /// Saved Places' row detail: how many there are, nothing when none.
    private var placesDetail: String? {
        placeCount.flatMap { $0 > 0 ? String(localized: "\($0) places", comment: "Saved places count") : nil }
    }

    /// Renames the current assistant (PATCH /managers/{id}); the hub keeps the name and pushes it to every device.
    private func saveName() async {
        let name = newName.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let manager = model.currentAssistant, let api = model.api,
              ManagersText.validName(name), name != displayName else {
            renaming = false
            return
        }
        do {
            try await api.renameManager(manager.id, to: name)
            if let group = model.hub?.group { await model.refreshManagerRoster(group) }
            Haptics.success()
            model.toast = Toast(String(localized: "Name saved"), style: .success)
            renaming = false
        } catch {
            renameError = error.shown ?? String(localized: "Can't reach the hub")
        }
    }
}

#endif

/// One thing Persona will do on its own: a task's next run.
struct AssistantUpcoming: Identifiable, Hashable {
    var id: String
    var at: Date
    var title: String
    var routine: Bool
    var detail: String
    var key: SessionKey?

    /// Soonest first; what is switched off is not coming up.
    static func merge(_ tasks: [APIClient.ScheduledTask]) -> [AssistantUpcoming] {
        var out: [AssistantUpcoming] = []
        for t in tasks where t.enabled {
            guard let next = t.nextRun ?? t.at else { continue }
            if t.repeats == .once {
                out.append(.init(id: "t-" + t.id, at: next, title: AssistantScheduleText.title(t), routine: false,
                                 detail: t.sessionID == nil ? String(localized: "Follow-up · new chat") : String(localized: "Follow-up · same chat"),
                                 key: t.sessionID.map { SessionKey(machineID: t.machineID ?? "", sessionID: $0) }))
            } else {
                out.append(.init(id: "t-" + t.id, at: next, title: AssistantScheduleText.title(t), routine: true,
                                 detail: AssistantScheduleText.sentence(t)))
            }
        }
        return out.sorted { $0.at < $1.at }
    }
}

/// A timeline row like Reminders': the time big on the left, what happens on the right.
struct AssistantUpcomingRow: View {
    var item: AssistantUpcoming

    var body: some View {
        if AppStyle.current.usesBeautifulUI { beautiful } else { plain }
    }

    /// The BeautifulUI style: its list row, the kind's mark, what and when, the time on the right.
    private var beautiful: some View {
        BUIListRow(item.title, detail: "\(item.detail) · \(AssistantScheduleText.until(item.at))",
                   value: "\(AssistantScheduleText.day(item.at)) \(AssistantScheduleText.hm(item.at))") {
            IconTile(item.routine ? Theme.Icon.recurring : Theme.Icon.followOn, tint: Theme.accent)
        }
        .accessibilityElement(children: .combine)
    }

    private var plain: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.l) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(AssistantScheduleText.hm(item.at))
                    .font(Theme.Font.heading.monospacedDigit())
                Text(AssistantScheduleText.day(item.at)).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
            }
            .scaledFrame(width: Theme.Size.box58, alignment: .leading)
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.sm) {
                    ThemedIcon(item.routine ? Theme.Icon.recurring : Theme.Icon.followOn)
                        .font(Theme.Font.labelHeavy)
                        .foregroundStyle(Theme.accent)
                    Text(item.title).font(Theme.Font.heading).lineLimit(1)
                }
                Text("\(item.detail) · \(AssistantScheduleText.until(item.at))")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
        .accessibilityElement(children: .combine)
    }
}

// MARK: - Run History

enum AssistantRunText {
    static func statusWord(_ phase: ScheduledRunPhase, quiet: Bool = false, ownerSkipped: Bool = false) -> String {
        switch phase {
        case .accepted: String(localized: "Received [Schedule Phase]")
        case .running: String(localized: "Running [Schedule Phase]")
        case .unconfirmed, .unknown: String(localized: "Result unconfirmed [Schedule Phase]")
        case .succeeded:
            quiet ? String(localized: "Nothing to report [Schedule Phase]") : String(localized: "Completed [Schedule Phase]")
        case .failed: String(localized: "Failed")
        case .skipped:
            ownerSkipped ? String(localized: "Skipped by you [Schedule Phase]") : String(localized: "Skipped")
        case .legacyRan: String(localized: "Ran")
        }
    }

    static func statusWord(_ r: APIClient.ScheduleRun) -> String {
        statusWord(r.resolvedPhase, quiet: r.quiet == true, ownerSkipped: r.ownerSkipped == true)
    }

    /// Semantic SF Symbol and tint for each scheduled run phase.
    /// Only `.succeeded` earns the green checkmark; receipt, running, unconfirmed/unknown, skipped, and legacy `ok`
    /// remain clearly distinct from both confirmed success and definite failure.
    static func symbol(_ phase: ScheduledRunPhase) -> (String, Color) {
        switch phase {
        case .succeeded: (Theme.Icon.successFilled, Theme.positive)
        case .running: (Theme.Icon.inProgress, StatusPalette.working.dot)
        case .accepted: (Theme.Icon.time, .secondary)
        case .unconfirmed, .unknown: (Theme.Icon.infoFilled, Theme.caution)
        case .failed: (Theme.Icon.errorFilled, Theme.danger)
        case .skipped: (Theme.Icon.skipped, .secondary)
        case .legacyRan: (Theme.Icon.time, .secondary)
        }
    }

    static func symbol(_ r: APIClient.ScheduleRun) -> (String, Color) {
        symbol(r.resolvedPhase)
    }

    /// Readable text color for a phase's status/detail line.
    static func detailColor(_ phase: ScheduledRunPhase) -> Color {
        switch phase {
        case .failed: Theme.danger
        case .unconfirmed, .unknown: Theme.cautionText
        case .running: StatusPalette.working.text
        case .succeeded, .accepted, .skipped, .legacyRan: .secondary
        }
    }

    /// "Completed · On time" / "Received" / "Running" / "Result unconfirmed" / "On time" (legacy) / "Run manually" / error.
    static func detail(_ r: APIClient.ScheduleRun, isSourceChat: Bool = false) -> String {
        let phase = r.resolvedPhase
        let word = statusWord(r)
        let manual = r.manual == true
        let trimmedError = r.error?.trimmingCharacters(in: .whitespacesAndNewlines)
        let errorText = trimmedError?.isEmpty == false ? trimmedError : nil
        let trimmedSummary = r.summary?.trimmingCharacters(in: .whitespacesAndNewlines)
        let summaryText = trimmedSummary?.isEmpty == false ? trimmedSummary : nil

        let base: String
        switch phase {
        case .accepted, .running, .unconfirmed, .unknown:
            base = manual ? "\(word) · \(String(localized: "Run manually"))" : word
        case .succeeded:
            if r.quiet == true {
                base = summaryText.map { "\(word) · \($0)" } ?? word
            } else if manual {
                base = "\(word) · \(String(localized: "Run manually"))"
            } else {
                base = "\(word) · \(timing(r))"
            }
        case .legacyRan:
            base = manual ? String(localized: "Run manually") : timing(r)
        case .failed:
            let reason = errorText ?? word
            base = manual ? "\(reason) · \(String(localized: "Run manually"))" : reason
        case .skipped:
            base = r.ownerSkipped == true ? word : (errorText ?? word)
        }

        if isSourceChat {
            return "\(base) · \(String(localized: "Open original chat [Schedule Phase]"))"
        }
        return base
    }

    private static func timing(_ r: APIClient.ScheduleRun) -> String {
        let late = r.at.timeIntervalSince(r.due)
        if late < 5 { return String(localized: "On time") }
        if late < 120 { return String(localized: "\(Int(late)) seconds late") }
        if late < 7200 { return String(localized: "\(Int(late / 60)) minutes late") }
        return String(localized: "\(Int(late / 3600)) hours late")
    }
}

/// Every run of a routine or follow-up, newest first; `ref` limits it to one of them. A run opens its conversation.
struct AssistantRunsView: View {
    @Environment(AppModel.self) private var model
    var ref: String?
    @State private var runs: [APIClient.ScheduleRun] = []
    @State private var loaded = false
    @State private var error: String?

    var body: some View {
        List {
            ForEach(days, id: \.0) { day, items in
                Section(day) {
                    ForEach(items) { r in AssistantRunRow(run: r) }
                }
            }
        }
        .themedPage()
        .overlay {
            if !loaded {
                ProgressView()
            } else if let error, runs.isEmpty {
                ContentUnavailableView("Can't Load Run History", systemImage: Theme.Icon.error, description: Text(error))
            } else if runs.isEmpty {
                ContentUnavailableView("No Runs Yet", systemImage: Theme.Icon.recent,
                                       description: Text("Every run of a scheduled task or follow-up, including failed and skipped ones, is listed here."))
            }
        }
        .pageTitle(String(localized: "Run History"))
        .task { await load() }
        .refreshable { await load() }
    }

    private var days: [(String, [APIClient.ScheduleRun])] {
        var out: [(String, [APIClient.ScheduleRun])] = []
        for r in runs {
            let d = AssistantScheduleText.day(r.at)
            if out.last?.0 == d { out[out.count - 1].1.append(r) } else { out.append((d, [r])) }
        }
        return out
    }

    private func load() async {
        guard let api = model.api else { return }
        do {
            runs = try await api.scheduleRuns(ref: ref).sorted { $0.at > $1.at } // one section per day
            error = nil
        } catch {
            self.error = error.shown ?? self.error
        }
        loaded = true
    }
}

struct AssistantRunRow: View {
    @Environment(AppModel.self) private var model
    var run: APIClient.ScheduleRun
    /// Inside one routine's page the title is the page's.
    var showTitle = true

    private var chatTarget: APIClient.ScheduleRun.ChatTarget? {
        run.chatTarget(fallbackMachine: model.assistantConfig?.machineID ?? model.hubMachineID)
    }

    var body: some View {
        if AppStyle.current.usesBeautifulUI { beautiful } else { plain }
    }

    /// BeautifulUI's task row: only confirmed `.succeeded` earns the green check; receipt, running, unconfirmed/unknown,
    /// skipped, and legacy records use calm, honest cues and keep execution or labeled source chats openable.
    @ViewBuilder private var beautiful: some View {
        let phase = run.resolvedPhase
        let target = chatTarget
        let detail = AssistantRunText.detail(run, isSourceChat: target?.isSource == true)
        let (symbol, tint) = AssistantRunText.symbol(phase)
        let itemStatus: TaskItem.Status = switch phase {
        case .succeeded: .completed
        case .failed: .failed
        default: .pending(step: 0)
        }
        let row = TaskRow(TaskItem(id: run.id, title: showTitle ? run.title : AssistantScheduleText.moment(run.at),
                                   subtitle: showTitle ? "\(AssistantScheduleText.hm(run.at)) · \(detail)" : detail,
                                   status: itemStatus),
                          shape: .plain, accessory: target != nil ? .disclosure : .none, subtitleLines: 2) {
            switch phase {
            case .succeeded:
                TaskBadge(.completed)
            case .failed:
                TaskBadge(.failed)
            case .skipped:
                Circle().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.rule)
                    .scaledFrame(width: Theme.Size.badge, height: Theme.Size.badge)
            case .accepted, .running, .unconfirmed, .unknown, .legacyRan:
                ThemedIcon(symbol).font(Theme.Font.heading).foregroundStyle(tint)
                    .scaledFrame(width: Theme.Size.badge, height: Theme.Size.badge)
            }
        } trailing: {
            EmptyView()
        } detail: {
            EmptyView()
        }
        if let target {
            Button {
                model.openAssistantConversation(model.inHub(target.key))
            } label: { row }
            .buttonStyle(.plain)
            .accessibilityHint(target.isSource ? String(localized: "Opens the original chat [Schedule Phase]") : String(localized: "Opens this run's chat"))
            .accessibilityIdentifier("assistant-run-\(run.id)")
        } else {
            row
                .accessibilityIdentifier("assistant-run-\(run.id)")
        }
    }

    @ViewBuilder private var plain: some View {
        let phase = run.resolvedPhase
        let target = chatTarget
        let (symbol, tint) = AssistantRunText.symbol(phase)
        let detail = AssistantRunText.detail(run, isSourceChat: target?.isSource == true)
        let content = HStack(spacing: Theme.Space.m) {
            ThemedIcon(symbol).font(Theme.Font.title).foregroundStyle(tint)
                .accessibilityLabel(AssistantRunText.statusWord(run))
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(showTitle ? run.title : AssistantScheduleText.moment(run.at))
                    .font(Theme.Font.heading).foregroundStyle(Color.primary).lineLimit(1)
                Text(showTitle ? "\(AssistantScheduleText.hm(run.at)) · \(detail)" : detail)
                    .font(Theme.Font.label)
                    .foregroundStyle(AssistantRunText.detailColor(phase))
                    .lineLimit(2)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            if target != nil {
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.captionStrong).foregroundStyle(Color(uiColor: .tertiaryLabel))
            }
        }
        if let target {
            Button {
                model.openAssistantConversation(model.inHub(target.key))
            } label: { content }
            .accessibilityHint(target.isSource ? String(localized: "Opens the original chat [Schedule Phase]") : String(localized: "Opens this run's chat"))
            .accessibilityIdentifier("assistant-run-\(run.id)")
        } else {
            content
                .accessibilityIdentifier("assistant-run-\(run.id)")
        }
    }
}
