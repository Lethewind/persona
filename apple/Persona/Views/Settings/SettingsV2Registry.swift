#if os(iOS)
import Foundation

/// The SwiftUI Settings shell can group and search the existing native destinations without owning their settings.
enum SettingsV2Registry {
    enum Group: String, CaseIterable, Identifiable {
        case capabilities, preferences, system

        var id: String { rawValue }

        var title: String {
            switch self {
            case .capabilities: String(localized: "Assistant & Capabilities")
            case .preferences: String(localized: "Experience [Settings V2]")
            case .system: String(localized: "Devices & System")
            }
        }

        var assistantScoped: Bool { self == .capabilities }
    }

    enum Category: String, CaseIterable, Identifiable, Hashable {
        case models, assistant, automation, agents, integrations
        case appearance, general, notifications
        case devices, labs

        var id: String { rawValue }

        var group: Group {
            switch self {
            case .models, .assistant, .automation, .agents, .integrations: .capabilities
            case .appearance, .general, .notifications: .preferences
            case .devices, .labs: .system
            }
        }

        var assistantScoped: Bool { group.assistantScoped }

        var title: String {
            switch self {
            case .general: String(localized: "General & Features")
            case .appearance: String(localized: "Appearance & Navigation")
            case .notifications: String(localized: "Notifications")
            case .assistant: String(localized: "Persona, Memory & Knowledge")
            case .automation: String(localized: "Automation & Safety")
            case .models: String(localized: "Models & Quota")
            case .agents: String(localized: "Agents & Repositories")
            case .integrations: String(localized: "Integrations & Extensions")
            case .devices: String(localized: "Devices & Hub")
            case .labs: String(localized: "About & Labs")
            }
        }

        func title(in model: AppModel) -> String {
            guard model.isDemo else { return title }
            switch self {
            case .agents: return String(localized: "Agents")
            case .devices: return String(localized: "Devices")
            case .labs: return String(localized: "About")
            default: return title
            }
        }

        fileprivate var directPage: SettingsPage? {
            switch self {
            case .models: .models
            case .assistant: .assistant
            case .agents: .agents
            case .integrations: .integrations
            case .appearance: .appearance
            case .notifications: .notifications
            case .automation, .general, .devices, .labs: nil
            }
        }

        var symbol: String {
            switch self {
            case .general: Theme.Icon.settings
            case .appearance: Theme.Icon.style
            case .notifications: Theme.Icon.notifications
            case .assistant: Theme.Icon.ai
            case .automation: Theme.Icon.schedule
            case .models: Theme.Icon.model
            case .agents: Theme.Icon.agents
            case .integrations: Theme.Icon.integrations
            case .devices: Theme.Icon.credentials
            case .labs: Theme.Icon.info
            }
        }

        /// Use the route to classify search results. Registered modules share General & Features.
        fileprivate init?(page: SettingsPage) {
            switch page {
            case .language, .messages, .translation, .storage, .meetings, .health, .alarms, .module,
                 .assistantProfile(.replySpeech): self = .general
            case .appearance, .themeColor, .style, .colorScheme, .layout, .conversationLayout, .sidebarPages: self = .appearance
            case .notifications: self = .notifications
            case .assistant, .persona, .managers, .knowledgeSelection, .skills,
                 .assistantProfile(.memory), .assistantProfile(.notes), .assistantProfile(.prompts),
                 .assistantProfile(.places): self = .assistant
            case .assistantProfile(.routines), .assistantProfile(.runs), .assistantProfile(.taskTrust),
                 .assistantProfile(.watches), .triage, .agentFollowUp, .standingAuthorizations,
                 .sent, .defaultPermissions: self = .automation
            case .models, .modelConfiguration: self = .models
            case .agents, .templates, .claude, .codex, .agy, .repositories: self = .agents
            case .integrations: self = .integrations
            case .pairing, .phoneData, .computers, .hubs, .hub, .sharingLinks, .publishedPages: self = .devices
            case .about, .labs: self = .labs
            default: return nil
            }
        }
    }

    struct SearchResult: Identifiable {
        let category: Category
        let entry: SettingsEntry
        var id: String { entry.id }
    }

    struct SearchResults {
        let categories: [Category]
        let entries: [SearchResult]
    }

    /// The shell supplies the device choices it already observes.
    struct DevicePreferences {
        var language: AppLanguage = .system
        var style: AppStyle = .glass
        var color: ThemeColor = .style
        var colorScheme: ColorSchemeChoice = .system
        var textSize: TextSize = .standard
        var translationEnabled = false
    }

    struct GroupSection: Identifiable, Equatable {
        let group: Group
        let categories: [Category]
        var id: Group { group }
    }

    enum HubBadge: Equatable {
        case update(String)
        case disconnected(String)
        case connected(String)

        var text: String {
            switch self {
            case .update(let text), .disconnected(let text), .connected(let text): text
            }
        }

        static func resolve(update: HubUpdateStatus?, looksConnected: Bool, connectionLabel: String) -> HubBadge {
            let updateText = SettingsHubVersion.update(update)
            if !updateText.isEmpty { return .update(updateText) }
            if !looksConnected { return .disconnected(connectionLabel) }
            let version = update?.version ?? ""
            return .connected(version.isEmpty ? String(localized: "Connected [Settings V2]") : version)
        }

        @MainActor static func status(for model: AppModel) -> HubBadge {
            resolve(update: model.hubUpdate, looksConnected: model.live.looksConnected, connectionLabel: SettingsHubLink.state(model))
        }
    }

    private static let homeSections = Group.allCases.map { group in
        GroupSection(group: group, categories: Category.allCases.filter { $0.group == group })
    }

    static func sections(modifiedOnly: Bool = false, modified: Set<Category> = []) -> [GroupSection] {
        guard modifiedOnly else { return homeSections }
        return homeSections.compactMap { section in
            let categories = section.categories.filter { modified.contains($0) }
            return categories.isEmpty ? nil : GroupSection(group: section.group, categories: categories)
        }
    }

    static func entries(in category: Category, for model: AppModel) -> [SettingsEntry] {
        let visible = catalog.filter { Category(page: $0.page) == category && $0.shows(in: model) }
        let pages = Set(visible.map(\.page))
        var added = Set<SettingsPage>()
        return visible.filter { entry in
            if let parent = navigationParent(of: entry.page), pages.contains(parent) { return false }
            return added.insert(destinationIdentity(entry.page)).inserted
        }
    }

    /// The native model, profile, runtime, integration, appearance and notification pages already own their subpages.
    static func destination(for category: Category, model: AppModel) -> SettingsPage {
        if category == .labs, model.isDemo { return .about }
        return category.directPage ?? .v2Category(category)
    }

    static func search(_ query: String, for model: AppModel) -> SearchResults {
        let words = query.split(whereSeparator: \.isWhitespace)
        guard !words.isEmpty else { return SearchResults(categories: [], entries: []) }
        let entries = searchIndex(for: model).filter { $0.entry.matches(query) }
        let matchedPages = Set(entries.map { destinationIdentity($0.entry.page) })
        let categories = Category.allCases.filter { category in
            let page = destination(for: category, model: model)
            let title = category.title(in: model)
            return !matchedPages.contains(page) && words.allSatisfy { title.localizedStandardContains(String($0)) }
        }
        return SearchResults(categories: categories, entries: entries)
    }

    /// Links incorporated into the existing native pages in v2. Their search results keep the same IDs and routes.
    static func links(to pages: Set<SettingsPage>, for model: AppModel) -> [SettingsEntry] {
        catalog.filter { pages.contains($0.page) && $0.shows(in: model) }
    }

    private static func navigationParent(of page: SettingsPage) -> SettingsPage? {
        switch page {
        case .themeColor, .style, .colorScheme, .layout, .conversationLayout, .sidebarPages: .appearance
        case .persona, .managers, .knowledgeSelection, .skills, .assistantProfile(.places),
             .assistantProfile(.notes), .assistantProfile(.memory), .assistantProfile(.prompts): .assistant
        case .claude, .codex, .agy, .templates, .repositories: .agents
        default: nil
        }
    }

    /// Several legacy routes render the same native page. Keep the route in search while keying navigation by its target.
    private static func destinationIdentity(_ page: SettingsPage) -> SettingsPage {
        switch page {
        case .modelConfiguration: .models
        case .assistantProfile(.standing): .standingAuthorizations
        case .assistantProfile(.agentFollowUp): .agentFollowUp
        default: page
        }
    }

    /// Marks categories with known non-default values. Missing profile fields carry no evidence of a change.
    static func modifiedCategories(state: APIClient.AssistantState?, device: DevicePreferences = .init()) -> Set<Category> {
        var modified: Set<Category> = []
        if device.language != .system || device.translationEnabled { modified.insert(.general) }
        if device.style != .glass || device.color != .style || device.colorScheme != .system || device.textSize != .standard {
            modified.insert(.appearance)
        }
        guard let state else { return modified }
        if state.mainTasksQuiet == false || state.ownerReplyApproval == true {
            modified.insert(.assistant)
        }
        if state.notes?.isEmpty == false || state.memoryDreaming == true || state.kbTopics == false { modified.insert(.assistant) }
        if state.startRequestedTasks == false || state.mainSupervisesOwnTasks == true || state.agentTasks == true ||
            state.orchestrationPolicy == "autonomous" {
            modified.insert(.automation)
        }
        if let mode = state.defaultPermissionMode, !mode.isEmpty, mode != "default" { modified.insert(.automation) }
        if let routing = state.agentCardSupervision, !routing.isEmpty, routing != "main_only" { modified.insert(.automation) }
        if let attendance = state.meetingAttendanceDefault, !attendance.isEmpty, attendance != "off" {
            modified.insert(.general)
        }
        if state.agentsHighlights == true {
            if state.placement(for: .agentsHighlights) == .advanced(.agentsHighlights) {
                modified.insert(.agents)
            } else {
                modified.insert(.labs)
            }
        }
        return modified
    }

    private static var catalog: [SettingsEntry] { SettingsCatalog.entries + directEntries }

    private static func searchIndex(for model: AppModel) -> [SearchResult] {
        catalog.compactMap { entry in
            guard entry.shows(in: model), let category = Category(page: entry.page) else { return nil }
            return SearchResult(category: category, entry: entry)
        }
    }

    /// Native subpages that v2 links directly. The legacy home and its search keep their existing catalog.
    private static let directEntries: [SettingsEntry] = [
        .init(id: "memory", title: String(localized: "Memory [Assistant Profile View 7a6335]"), symbol: Theme.Icon.memory,
              group: .assistant, page: .assistantProfile(.memory), aliases: ""),
        .init(id: "about-me", title: String(localized: "About Me"), symbol: Theme.Icon.person,
              group: .assistant, page: .assistantProfile(.notes), aliases: ""),
        .init(id: "saved-places", title: String(localized: "Saved Places"), symbol: Theme.Icon.place,
              group: .assistant, page: .assistantProfile(.places), aliases: ""),
        .init(id: "repositories", title: String(localized: "Repositories"), symbol: Theme.Icon.gitRepository,
              group: .assistant, page: .repositories, aliases: "Git", shown: .pairedHub),
        .init(id: "skills", title: String(localized: "Skills"), symbol: Theme.Icon.skills,
              group: .assistant, page: .skills, aliases: "CLI"),
        .init(id: "saved-prompts", title: String(localized: "Saved Prompts"), symbol: Theme.Icon.quickCommands,
              group: .assistant, page: .assistantProfile(.prompts), aliases: ""),
        .init(id: "routines", title: String(localized: "Scheduled Tasks"), symbol: Theme.Icon.schedule,
              group: .assistant, page: .assistantProfile(.routines), aliases: String(localized: "Routines"), shown: .scheduledTasks),
        .init(id: "routine-runs", title: String(localized: "Run History"), symbol: Theme.Icon.recent,
              group: .assistant, page: .assistantProfile(.runs), aliases: ""),
        .init(id: "task-trust", title: String(localized: "Auto-Start Tasks"), symbol: Theme.Icon.taskTrust,
              group: .assistant, page: .assistantProfile(.taskTrust), aliases: ""),
        .init(id: "watches", title: String(localized: "Watching for You"), symbol: Theme.Icon.watching,
              group: .assistant, page: .assistantProfile(.watches), aliases: "", row: "assistant-watches"),
        .init(id: "sent", title: String(localized: "Records sent as you"), symbol: Theme.Icon.sentAsYou,
              group: .assistant, page: .sent, aliases: "", shown: .pairedHub),
        .init(id: "default-permissions", title: String(localized: "Default Permissions"), symbol: Theme.Icon.permissions,
              group: .assistant, page: .defaultPermissions, aliases: String(localized: "Tool permissions, approval routing, supervisor"), shown: .pairedHub),
        .init(id: "reply-speech", title: String(localized: "Read Replies Aloud"), symbol: Theme.Icon.answersAloud,
              group: .assistant, page: .assistantProfile(.replySpeech), aliases: "", shown: .phone, row: "reply-speech-settings")
    ]
}
#endif
