import SwiftUI

// Assistant Profile › Agent Follow-Up (#7005): the web's Settings › Assistant "Starting tasks" and "Agent follow-up"
// groups (`web/src/views/settings/AssistantSettings.tsx`, `AgentAutoNaming.tsx`) on iPhone and iPad. Every row is the
// hub's value in effect from `GET /api/v1/assistant`; a hub that leaves a field out has no row for it. A change shows at
// once and is one sparse `PUT /api/v1/assistant` naming the assistant it was read from; a refusal puts the hub's value
// back. "Tell supervisors about new messages" (`inbox_signals`) is not here: it moves to the Inbox's own settings (#4524).

/// The page's state and its writes (MVVM), so tests run it against a `FakeHub`.
@Observable @MainActor final class AgentFollowUpModel {
    struct Deps {
        var api: () -> APIClient?
        /// What the app already holds for the current assistant: shown at once, before the page's own read answers.
        var held: () -> APIClient.AssistantState?
        /// The hub's answer to a write, for the rest of the app (the background supervisor's rows read it).
        var saved: (APIClient.AssistantState) -> Void
        var toast: (Toast) -> Void

        @MainActor static var live: Deps {
            let app = AppModel.shared
            let scope = AssistantSettingsRequestScope(app)
            return Deps(api: { scope.api(app) },
                        held: { AssistantSettingsRequestScope(app) == scope ? app.assistantConfig : nil },
                        saved: { state in if AssistantSettingsRequestScope(app) == scope { app.assistantSettingsSaved(state) } },
                        toast: { app.toast = $0 })
        }
    }

    /// One field of the page, as it is written.
    enum Change: Equatable {
        case startRequested(Bool)
        case defaultPermission(String)
        case workspace(String)
        /// confirmAutonomous: the owner confirmed Full Autonomy on this device; sent only with `autonomous` (the hub refuses
        /// that tier without it, and never needs it to step down).
        case orchestrationPolicy(String, confirmAutonomous: Bool = false)
        /// One of the three prompt-slimming switches (#29028), saved on its own.
        case promptSlim(AgentFollowUpText.PromptSlim, Bool)
        case mainSupervises(Bool)
        case digestEnabled(Bool)
        case digestBatch(Int)
        case digestTodoInterval(Int)
        case digestDedupWindow(Int)
        case agentTasks(Bool)
        case waitUntil(Bool)
        case closeEndedTerminals(Bool)
        case herdrTerminalReclaim(Bool)
        case herdrTerminalGrace(Int)
        case idleHours(Int)
        case archiveDays(Int)
        case naming(Bool)
        case namingMax(Int)
        case namingInterval(Int)

        enum Field: Hashable { case startRequested, defaultPermission, workspace, orchestrationPolicy, promptSlim(AgentFollowUpText.PromptSlim), mainSupervises, digestEnabled, digestBatch, digestTodoInterval, digestDedupWindow, agentTasks, waitUntil, closeEndedTerminals, herdrTerminalReclaim, herdrTerminalGrace, idleHours, archiveDays, naming, namingMax, namingInterval }

        var field: Field {
            switch self {
            case .startRequested: .startRequested
            case .defaultPermission: .defaultPermission
            case .workspace: .workspace
            case .orchestrationPolicy: .orchestrationPolicy
            case .promptSlim(let which, _): .promptSlim(which)
            case .mainSupervises: .mainSupervises
            case .digestEnabled: .digestEnabled
            case .digestBatch: .digestBatch
            case .digestTodoInterval: .digestTodoInterval
            case .digestDedupWindow: .digestDedupWindow
            case .agentTasks: .agentTasks
            case .waitUntil: .waitUntil
            case .closeEndedTerminals: .closeEndedTerminals
            case .herdrTerminalReclaim: .herdrTerminalReclaim
            case .herdrTerminalGrace: .herdrTerminalGrace
            case .idleHours: .idleHours
            case .archiveDays: .archiveDays
            case .naming: .naming
            case .namingMax: .namingMax
            case .namingInterval: .namingInterval
            }
        }

        /// The request: this field alone.
        var body: APIClient.AssistantConfigBody {
            var b = APIClient.AssistantConfigBody()
            switch self {
            case .startRequested(let on): b.startRequestedTasks = on
            case .defaultPermission(let mode): b.defaultPermissionMode = mode
            case .workspace(let value): b.taskWorkspacePreference = value
            case .orchestrationPolicy(let value, let confirmAutonomous):
                b.orchestrationPolicy = value
                if confirmAutonomous && value == AgentFollowUpText.autonomousPolicy { b.confirmAutonomous = true }
            case .promptSlim(let which, let on):
                switch which {
                case .runtime: b.promptRuntimeSlim = on
                case .contextDedup: b.promptContextDedup = on
                case .worker: b.promptWorkerSlim = on
                }
            case .mainSupervises(let on): b.mainSupervisesOwnTasks = on
            case .digestEnabled(let on): b.supervisionDigestEnabled = on
            case .digestBatch(let n): b.supervisionBatchMinutes = n
            case .digestTodoInterval(let n): b.supervisionTodoIntervalMinutes = n
            case .digestDedupWindow(let n): b.supervisionDedupWindowMinutes = n
            case .agentTasks(let on): b.agentTasks = on
            case .waitUntil(let on): b.waitUntil = on
            case .closeEndedTerminals(let on): b.closeEndedTerminals = on
            case .herdrTerminalReclaim(let on): b.herdrTerminalReclaim = on
            case .herdrTerminalGrace(let minutes): b.herdrTerminalGraceMinutes = minutes
            case .idleHours(let hours): b.idleCloseHours = hours
            case .archiveDays(let days): b.archiveClosedDays = days
            case .naming(let on): b.agentAutoNaming = on
            case .namingMax(let n): b.agentAutoNamingMax = n
            case .namingInterval(let hours): b.agentAutoNamingIntervalHours = hours
            }
            return b
        }

        func apply(to s: inout APIClient.AssistantState) {
            switch self {
            case .startRequested(let on): s.startRequestedTasks = on
            case .defaultPermission(let mode): s.defaultPermissionMode = mode
            case .workspace(let value): s.taskWorkspacePreference = value
            case .orchestrationPolicy(let value, _): s.orchestrationPolicy = value
            case .promptSlim(let which, let on): which.set(on, in: &s)
            case .mainSupervises(let on): s.mainSupervisesOwnTasks = on
            case .digestEnabled(let on): s.supervisionDigestEnabled = on
            case .digestBatch(let n): s.supervisionBatchMinutes = n
            case .digestTodoInterval(let n): s.supervisionTodoIntervalMinutes = n
            case .digestDedupWindow(let n): s.supervisionDedupWindowMinutes = n
            case .agentTasks(let on): s.agentTasks = on
            case .waitUntil(let on): s.waitUntil = on
            case .closeEndedTerminals(let on): s.closeEndedTerminals = on
            case .herdrTerminalReclaim(let on): s.herdrTerminalReclaim = on
            case .herdrTerminalGrace(let minutes): s.herdrTerminalGraceMinutes = minutes
            case .idleHours(let hours): s.idleCloseHours = hours
            case .archiveDays(let days): s.archiveClosedDays = days
            case .naming(let on): s.agentAutoNaming = on
            case .namingMax(let n): s.agentAutoNamingMax = n
            case .namingInterval(let hours): s.agentAutoNamingIntervalHours = hours
            }
        }
    }

    /// The field's value copied from `source` into `target`, when `source` has it.
    static func copy(_ field: Change.Field, from source: APIClient.AssistantState, to target: inout APIClient.AssistantState) {
        switch field {
        case .startRequested: if let v = source.startRequestedTasks { target.startRequestedTasks = v }
        case .defaultPermission: if let v = source.defaultPermissionMode { target.defaultPermissionMode = v }
        case .workspace: if let v = source.taskWorkspacePreference { target.taskWorkspacePreference = v }
        case .orchestrationPolicy:
            if let v = source.orchestrationPolicy { target.orchestrationPolicy = v }
            // A tier change moves the switches' effective values with it (on under Autonomous), and the notice may go.
            for which in AgentFollowUpText.PromptSlim.allCases { if let v = which.value(in: source) { which.set(v, in: &target) } }
            target.orchestrationPolicyNotice = source.orchestrationPolicyNotice
        case .promptSlim(let which): if let v = which.value(in: source) { which.set(v, in: &target) }
        case .mainSupervises: if let v = source.mainSupervisesOwnTasks { target.mainSupervisesOwnTasks = v }
        case .digestEnabled: if let v = source.supervisionDigestEnabled { target.supervisionDigestEnabled = v }
        case .digestBatch: if let v = source.supervisionBatchMinutes { target.supervisionBatchMinutes = v }
        case .digestTodoInterval: if let v = source.supervisionTodoIntervalMinutes { target.supervisionTodoIntervalMinutes = v }
        case .digestDedupWindow: if let v = source.supervisionDedupWindowMinutes { target.supervisionDedupWindowMinutes = v }
        case .agentTasks: if let v = source.agentTasks { target.agentTasks = v }
        case .waitUntil: if let v = source.waitUntil { target.waitUntil = v }
        case .closeEndedTerminals: if let v = source.closeEndedTerminals { target.closeEndedTerminals = v }
        case .herdrTerminalReclaim: if let v = source.herdrTerminalReclaim { target.herdrTerminalReclaim = v }
        case .herdrTerminalGrace: if let v = source.herdrTerminalGraceMinutes { target.herdrTerminalGraceMinutes = v }
        case .idleHours: if let v = source.idleCloseHours { target.idleCloseHours = v }
        case .archiveDays: if let v = source.archiveClosedDays { target.archiveClosedDays = v }
        case .naming: if let v = source.agentAutoNaming { target.agentAutoNaming = v }
        case .namingMax: if let v = source.agentAutoNamingMax { target.agentAutoNamingMax = v }
        case .namingInterval: if let v = source.agentAutoNamingIntervalHours { target.agentAutoNamingIntervalHours = v }
        }
    }

    /// One pending Full Autonomy confirmation. The alert's button passes back the one it was shown with, so closing
    /// the alert (SwiftUI writes `isPresented = false` before running the button) never loses the owner's answer.
    struct AutonomousConfirmation: Equatable, Identifiable, Sendable {
        let id: UUID
        init(id: UUID = UUID()) { self.id = id }
    }

    private(set) var state: APIClient.AssistantState?
    /// Why the first read failed; with values on screen a failed refresh says so in a toast instead.
    private(set) var error: String?
    /// Fields with a write out: their control waits for it.
    private(set) var saving: Set<Change.Field> = []
    /// True while the Full Autonomy confirmation is on screen: nothing is sent until the owner confirms it.
    private(set) var autonomousConfirmShown = false
    /// The confirmation the alert asks about; only its own button's answer, given once, sends the write.
    private(set) var autonomousConfirmation: AutonomousConfirmation?

    @ObservationIgnored private let deps: Deps
    /// The client of the assistant the page opened for, kept from its first use.
    @ObservationIgnored private var client: APIClient?
    @ObservationIgnored private var reads = 0

    init(deps: Deps = .live) { self.deps = deps }

    private var api: APIClient? {
        if client == nil { client = deps.api()?.currentAssistantSettings() }
        return client
    }

    /// The writes name the manager that answered the read, the default's too: the hub takes the session-name settings
    /// only from a request that names its manager.
    private var writer: APIClient? {
        guard let api else { return nil }
        if let manager = state?.manager, !manager.isEmpty { return api.manager(manager) }
        return api
    }

    /// The session-name rows: only from a hub that has all three settings and says which manager it is.
    var namesShown: Bool {
        guard let s = state, s.agentAutoNaming != nil, let max = s.agentAutoNamingMax, let every = s.agentAutoNamingIntervalHours else { return false }
        return !(s.manager ?? "").isEmpty && (1...AgentFollowUpText.maxNames).contains(max) && (0...AgentFollowUpText.maxHours).contains(every)
    }

    /// Whether the hub has any of this page's settings: the profile shows its row only then. Default Permissions lives
    /// in Settings › Agent and the Direction sheet, so that field alone must not open a page with none of its own rows.
    static func offered(_ s: APIClient.AssistantState?) -> Bool {
        guard let s else { return false }
        return s.startRequestedTasks != nil || s.taskWorkspacePreference != nil || !(s.orchestrationPolicy ?? "").isEmpty || s.mainSupervisesOwnTasks != nil || s.agentTasks != nil
            || s.supervisionDigestEnabled != nil || s.idleCloseHours != nil || s.archiveClosedDays != nil || s.agentAutoNaming != nil || s.closeEndedTerminals != nil
    }

    func load() async {
        // A confirmation whose alert has gone without an answer is stale once the page reads again.
        if !autonomousConfirmShown { autonomousConfirmation = nil }
        // What the app already holds shows at once; the read below brings the hub's latest.
        if state == nil { state = deps.held() }
        guard let api else {
            error = String(localized: "Not connected to the hub yet")
            return
        }
        reads += 1
        let read = reads
        do {
            var fresh = try await api.assistant()
            guard read == reads else { return }
            // A write still out keeps the value it asked for until its answer.
            if let shown = state { for field in saving { Self.copy(field, from: shown, to: &fresh) } }
            state = fresh
            error = nil
        } catch {
            guard read == reads, !error.isCancellation else { return }
            let text = error.shown ?? String(localized: "Can't reach the hub")
            if state != nil { deps.toast(Toast(String(localized: "Didn't refresh: \(text)"), style: .error)) } else { self.error = text }
        }
    }

    /// Shows the change at once, sends it alone, and keeps the hub's answer for that field; a refusal puts back the value
    /// the page had and says why.
    func set(_ change: Change) async {
        guard let api = writer, var shown = state, !saving.contains(change.field) else { return }
        let before = shown
        change.apply(to: &shown)
        state = shown
        saving.insert(change.field)
        defer { saving.remove(change.field) }
        do {
            let answer = try await api.setAssistant(change.body)
            if case .defaultPermission(let mode) = change, answer.defaultPermissionMode != mode {
                throw APIError(status: 0, message: String(localized: "The hub did not confirm the new-conversation permission."))
            }
            // The echo must carry the tier asked for; `orchestration_policy_notice` (#29028) is information only and never
            // makes a write fail. Only Guided and Full Autonomy are written, so the hub answers with the tier asked for.
            if case .orchestrationPolicy(let policy, _) = change {
                let ownerMatches = (before.manager ?? "").isEmpty || answer.manager == before.manager
                if !ownerMatches || answer.orchestrationPolicy != policy {
                    throw APIError(status: 0, message: String(localized: "The assistant did not confirm the task orchestration policy. Reload before trying again."))
                }
            }
            if var now = state { Self.copy(change.field, from: answer, to: &now); state = now }
            deps.saved(answer)
        } catch {
            if var now = state { Self.copy(change.field, from: before, to: &now); state = now }
            let text = error.shown ?? String(localized: "Can't reach the hub")
            deps.toast(Toast(String(localized: "Couldn't save: \(text) [Agent Follow-Up]"), style: .error))
        }
    }

    /// Picks an orchestration policy from the settings UI. Two tiers since #29028: Guided saves at once; Autonomous
    /// only asks first (`autonomousConfirmShown`); stepping down from it saves at once. An older hub still on the retired
    /// `model_led` shows Guided, and choosing Guided there writes `guided`.
    func chooseOrchestrationPolicy(_ policy: String) async {
        guard let current = state?.orchestrationPolicy,
              policy != current, AgentFollowUpText.orchestrationPolicies.contains(policy),
              !saving.contains(.orchestrationPolicy), !autonomousConfirmShown else { return }
        if policy == AgentFollowUpText.autonomousPolicy {
            autonomousConfirmation = AutonomousConfirmation()
            autonomousConfirmShown = true
            return
        }
        // Another choice drops a confirmation left behind by an alert that closed without an answer.
        autonomousConfirmation = nil
        await set(.orchestrationPolicy(policy))
    }

    /// The owner confirmed Full Autonomy: the one write that carries `confirm_autonomous: true`. It takes the
    /// confirmation the alert was shown with, not whether the alert is still up: SwiftUI may close it first.
    func confirmAutonomous(_ confirmation: AutonomousConfirmation) async {
        guard autonomousConfirmation == confirmation else { return }
        autonomousConfirmation = nil
        autonomousConfirmShown = false
        guard state?.orchestrationPolicy != AgentFollowUpText.autonomousPolicy else { return }
        await set(.orchestrationPolicy(AgentFollowUpText.autonomousPolicy, confirmAutonomous: true))
    }

    /// The alert closed: it is no longer shown, but closing answers nothing (lessons/ios.md, #1830); the buttons answer.
    func autonomousConfirmClosed() { autonomousConfirmShown = false }

    /// The owner cancelled the Full Autonomy confirmation: the policy stays as it was and nothing is sent.
    func cancelAutonomous() {
        autonomousConfirmation = nil
        autonomousConfirmShown = false
    }
}

/// The shared new-conversation permission control. Settings › Agent and a direction's title menu use this same picker,
/// backed by the manager's `default_permission_mode`; neither place creates a second setting.
struct DefaultPermissionPicker: View {
    let page: AgentFollowUpModel
    let mode: String

    var body: some View {
        Picker(selection: Binding(get: { mode }, set: { value in
            guard value != mode else { return }
            Task { await page.set(.defaultPermission(value)) }
        })) {
            ForEach(SessionModes.listed(SessionModes.assistantModes, current: mode)) { option in
                Text(option.title).lineLimit(1).tag(option.id)
            }
        } label: {
            Label { Text("New Conversation Permissions").lineLimit(2) } icon: { ThemedIcon(Theme.Icon.permissions) }
        }
        .pickerStyle(.menu)
        .disabled(page.saving.contains(.defaultPermission))
        .accessibilityIdentifier("default-permission-mode")
    }
}

/// Unified Settings › Permissions section backed by the manager's Agent default permission, supervisor approval
/// routing, dispatch role exceptions, and Persona's own permissions.
struct DefaultPermissionsSettingsSection: View {
    var body: some View {
        AgentPermissionsSections()
    }
}

/// The direction title menu's destination: exactly the section in Settings › Agent, not a direction-specific override.
struct DefaultPermissionsView: View {
    var body: some View {
        SettingsForm { DefaultPermissionsSettingsSection() }
            .themedGroupedPage()
            .detailTitle(String(localized: "Default Permissions"))
            .navigationBarTitleDisplayMode(.inline)
    }
}

/// The page's words and its menus' values.
enum AgentFollowUpText {
    /// The hub's bounds (assistant/tasks_idle.go, agent_archive_auto.go, agent_naming_settings.go).
    static let maxHours = 8760
    static let maxDays = 3650
    static let maxNames = 1000

    static let idlePresets = [0, 1, 2, 4, 8, 12, 24, 48, 168]
    static let archivePresets = [0, 1, 3, 7, 14, 30, 90]
    /// 1000 is the hub's most, shown as Unlimited.
    static let namePresets = [1, 3, 5, 10, maxNames]
    static let intervalPresets = [6, 12, 24, 48, 168]
    static let digestMinutePresets = [0, 5, 10, 30, 60, 120, 1440]
    /// Full Autonomy: opt-in, confirmed by the owner on the device (`confirm_autonomous`).
    static let autonomousPolicy = "autonomous"
    static let guidedPolicy = "guided"
    /// The two tiers offered (#29028). The retired `model_led` is never offered or written.
    static let orchestrationPolicies = [guidedPolicy, autonomousPolicy]
    /// `orchestration_policy_notice` after the hub moved a stored or written `model_led` to `guided` (#29028).
    static let modelLedRetiredNotice = "model_led_retired"

    /// The tier shown for a reported policy: an older hub's `model_led` reads as Guided, as the hub now treats it.
    /// Any other unknown value is shown as it is.
    static func displayedPolicy(_ value: String) -> String {
        value == "model_led" ? guidedPolicy : value
    }

    static func orchestrationPolicyLabel(_ value: String) -> String {
        switch value {
        case guidedPolicy: String(localized: "Guided (default)")
        case autonomousPolicy: String(localized: "Full Autonomy")
        default: value
        }
    }

    /// The three prompt-slimming switches the hub keeps as their own settings (#29028).
    enum PromptSlim: String, CaseIterable, Hashable, Sendable {
        case runtime = "prompt_runtime_slim"
        case contextDedup = "prompt_context_dedup"
        case worker = "prompt_worker_slim"

        func value(in s: APIClient.AssistantState) -> Bool? {
            switch self {
            case .runtime: s.promptRuntimeSlim
            case .contextDedup: s.promptContextDedup
            case .worker: s.promptWorkerSlim
            }
        }

        func set(_ on: Bool, in s: inout APIClient.AssistantState) {
            switch self {
            case .runtime: s.promptRuntimeSlim = on
            case .contextDedup: s.promptContextDedup = on
            case .worker: s.promptWorkerSlim = on
            }
        }

        /// Under Full Autonomy a switch the hub reports on is read-only. A hub from before #29028 may let a saved `false`
        /// win there: that switch stays editable, because on that hub what is saved is what applies.
        func locked(in s: APIClient.AssistantState) -> Bool {
            s.orchestrationPolicy == AgentFollowUpText.autonomousPolicy && value(in: s) == true
        }

        var title: String {
            switch self {
            case .runtime: String(localized: "Shorter Assistant Instructions")
            case .contextDedup: String(localized: "Fewer Repeated Context")
            case .worker: String(localized: "Shorter Task Worker Instructions")
            }
        }

        var hint: String {
            switch self {
            case .runtime: String(localized: "Shorter instructions tailored to the active runtime.")
            case .contextDedup: String(localized: "Groups follow-ups for the same task and skips repeating About Me after compaction.")
            case .worker: String(localized: "Newly started task workers get shorter instructions.")
            }
        }
    }

    /// "12 hours", "2 days", "1 week": the largest whole unit; 0 is `never`.
    static func hours(_ h: Int, never: String) -> String {
        guard h > 0 else { return never }
        if h % 168 == 0 { return Duration.seconds(h * 3600).formatted(.units(allowed: [.weeks], width: .wide)) }
        if h % 24 == 0 { return Duration.seconds(h * 3600).formatted(.units(allowed: [.days], width: .wide)) }
        return Duration.seconds(h * 3600).formatted(.units(allowed: [.hours], width: .wide))
    }

    static func days(_ d: Int, never: String) -> String {
        guard d > 0 else { return never }
        return Duration.seconds(d * 86400).formatted(.units(allowed: [.days], width: .wide))
    }

    static func names(_ n: Int) -> String {
        n >= maxNames ? String(localized: "Unlimited [Agent Follow-Up]") : n.formatted()
    }

    static func minutes(_ n: Int) -> String {
        n == 0 ? String(localized: "Off / no extra wait [Agent Follow-Up minutes]") : String.localizedStringWithFormat(String(localized: "%lld min [Agent Follow-Up minutes]"), n)
    }

    /// A menu's choices: the presets, and a value set elsewhere (the web, the assistant) where it sorts among them.
    static func choices(_ presets: [Int], current: Int?) -> [Int] {
        guard let current, !presets.contains(current) else { return presets }
        return (presets + [current]).sorted()
    }
}

/// Assistant Profile › Agent Follow-Up: how Persona starts the work it hands out, who follows it up, how it tidies up,
/// and what it does with unhelpful session names.
struct AgentFollowUpView: View {
    @State private var page = AgentFollowUpModel()
    /// The owner dismissed the one-time "Model-led was retired" notice on this device (#29028); nothing goes to the hub.
    @StoredValue("assistant.orchestrationNotice.modelLedRetiredSeen") private var modelLedRetiredNoticeSeen = false
    /// The menu whose Custom… is being typed, and what is typed.
    @State private var custom: Custom?
    @State private var typed = ""

    /// The value a menu's Custom… asks for.
    struct Custom: Identifiable {
        enum Kind { case idleHours, archiveDays, namingMax, namingInterval, digestBatch, digestTodoInterval, digestDedupWindow, herdrTerminalGrace }
        var kind: Kind
        var id: Kind { kind }

        var range: ClosedRange<Int> {
            switch kind {
            case .idleHours, .namingInterval: 1...AgentFollowUpText.maxHours
            case .archiveDays: 1...AgentFollowUpText.maxDays
            case .namingMax: 1...AgentFollowUpText.maxNames
            case .digestBatch, .digestTodoInterval, .digestDedupWindow: 0...1440
            case .herdrTerminalGrace: 1...1440
            }
        }

        var title: String {
            switch kind {
            case .idleHours: String(localized: "Stop After How Many Hours?")
            case .archiveDays: String(localized: "Archive After How Many Days?")
            case .namingMax: String(localized: "How Many Name Changes?")
            case .namingInterval: String(localized: "Update Every How Many Hours?")
            case .digestBatch: String(localized: "Routine Message Window in Minutes?")
            case .herdrTerminalGrace: String(localized: "Terminal Reclaim Grace Period")
            case .digestTodoInterval: String(localized: "Minimum Task Gap in Minutes?")
            case .digestDedupWindow: String(localized: "Reminder Dedup Window in Minutes?")
            }
        }

        /// The field's placeholder: the range, in digits.
        var hint: String { "\(range.lowerBound)–\(range.upperBound)" }

        func change(_ n: Int) -> AgentFollowUpModel.Change {
            switch kind {
            case .idleHours: .idleHours(n)
            case .archiveDays: .archiveDays(n)
            case .namingMax: .namingMax(n)
            case .namingInterval: .namingInterval(n)
            case .digestBatch: .digestBatch(n)
            case .herdrTerminalGrace: .herdrTerminalGrace(n)
            case .digestTodoInterval: .digestTodoInterval(n)
            case .digestDedupWindow: .digestDedupWindow(n)
            }
        }
    }

    /// A menu's tag for Custom…: never a value.
    private static let customTag = -1

    var body: some View {
        SettingsForm {
            if let s = page.state {
                startingSection(s)
                orchestrationSection(s)
                followUpSection(s)
                digestSection(s)
                ParkWatchAutoApproveSection(state: s)
                tidyingSection(s)
                terminalsSection(s)
                if page.namesShown { namesSection(s) }
            } else if let error = page.error {
                EmptyStateView(symbol: Theme.Icon.error, title: String(localized: "Couldn't load [Agent Follow-Up]"), message: error,
                               action: (title: String(localized: "Retry [Components b8784c]"), run: { Task { await page.load() } }))
                    .listRowBackground(Color.clear)
            }
        }
        .overlay { if page.state == nil && page.error == nil { ProgressView() } }
        .themedGroupedPage()
        .pageTitle(String(localized: "Agent Follow-Up"))
        .navigationBarTitleDisplayMode(.inline)
        .task { await page.load() }
        .refreshable { await page.load() }
        .alert(custom?.title ?? "", isPresented: Binding(get: { custom != nil }, set: { if !$0 { custom = nil } }), presenting: custom) { c in
            TextField(c.hint, text: $typed)
                #if os(iOS)
                .keyboardType(.numberPad)
                #endif
            Button(String(localized: "Cancel"), role: .cancel) {}
            Button(String(localized: "Save")) {
                if let n = Int(typed.trimmingCharacters(in: .whitespaces)), c.range.contains(n) { Task { await page.set(c.change(n)) } }
            }
            .disabled(Int(typed.trimmingCharacters(in: .whitespaces)).map { !c.range.contains($0) } ?? true)
        } message: { c in
            Text("A whole number from \(c.range.lowerBound) to \(c.range.upperBound).")
        }
        // Closing the alert only hides it: the button carries the confirmation it was shown with (#26456).
        .alert(String(localized: "Turn On Full Autonomy?"),
               isPresented: Binding(get: { page.autonomousConfirmShown }, set: { if !$0 { page.autonomousConfirmClosed() } }),
               presenting: page.autonomousConfirmation) { confirmation in
            Button(String(localized: "Cancel"), role: .cancel) { page.cancelAutonomous() }
            Button(String(localized: "Turn On Full Autonomy")) { Task { await page.confirmAutonomous(confirmation) } }
        } message: { _ in
            Text("Routine plans, scheduling, outgoing messages and everyday phone changes run without a confirmation card, and each one is recorded. Physical passwords, sign-ins and two-factor codes, private-space boundaries, locks and security systems, system permissions, clipboard files and details only you know still ask you. The three prompt options turn on with it. Switching back to Guided takes effect at once.")
        }
    }

    // MARK: Sections

    @ViewBuilder private func startingSection(_ s: APIClient.AssistantState) -> some View {
        if s.startRequestedTasks != nil || s.taskWorkspacePreference != nil {
            Section {
                if let on = s.startRequestedTasks {
                    SettingsSwitchRow(title: String(localized: "Start What I Ask Right Away"), symbol: Theme.Icon.run, titleLines: 2,
                                      accessibilityID: "followup-start-requested", isOn: binding(on) { .startRequested($0) })
                        .disabled(page.saving.contains(.startRequested))
                }
                if let preference = s.taskWorkspacePreference {
                    Picker(selection: Binding(get: { preference }, set: { v in Task { await page.set(.workspace(v)) } })) {
                        Text("Existing Workspaces").lineLimit(1).tag("prefer-existing")
                        Text("New Workspaces").lineLimit(1).tag("prefer-new")
                    } label: {
                        Label { Text("New Tasks Prefer").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.folder) }
                    }
                    .pickerStyle(.menu)
                    .disabled(page.saving.contains(.workspace))
                    .accessibilityIdentifier("followup-workspace")
                }
            } header: {
                Text("Starting tasks [Agent Follow-Up]")
            } footer: {
                Text("On by default: what you ask for in a chat starts at once; tasks Persona thinks of itself still wait for Start. Read-only tasks never get a new workspace, and a busy folder gets its own copy.")
            }
        }
    }

    @ViewBuilder private func orchestrationSection(_ s: APIClient.AssistantState) -> some View {
        if let policy = s.orchestrationPolicy, !policy.isEmpty {
            let shown = AgentFollowUpText.displayedPolicy(policy)
            Section {
                Picker(selection: Binding(get: { shown }, set: { value in
                    // An older hub's model_led shows as Guided; choosing Guided there writes guided.
                    guard value != policy, AgentFollowUpText.orchestrationPolicies.contains(value) else { return }
                    Task { await page.chooseOrchestrationPolicy(value) }
                })) {
                    if !AgentFollowUpText.orchestrationPolicies.contains(shown) {
                        Text(shown).lineLimit(1).tag(shown)
                    }
                    ForEach(AgentFollowUpText.orchestrationPolicies, id: \.self) { option in
                        Text(AgentFollowUpText.orchestrationPolicyLabel(option)).lineLimit(1).tag(option)
                    }
                } label: {
                    Label { Text("Task Orchestration").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.supervised) }
                }
                .pickerStyle(.menu)
                .disabled(page.saving.contains(.orchestrationPolicy))
                .accessibilityIdentifier("followup-orchestration-policy")

                if s.orchestrationPolicyNotice == AgentFollowUpText.modelLedRetiredNotice && !modelLedRetiredNoticeSeen {
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        Text("Model-led was retired, and what it did is now part of Full Autonomy. This hub was on Model-led, so it now uses Guided. Turn on Full Autonomy if you want Persona to handle more on its own.")
                            .font(Theme.Font.caption)
                            .fixedSize(horizontal: false, vertical: true)
                        Button(String(localized: "Got It [Task Orchestration notice]")) { modelLedRetiredNoticeSeen = true }
                            .font(Theme.Font.label)
                            .accessibilityIdentifier("followup-orchestration-notice-dismiss")
                    }
                    .accessibilityIdentifier("followup-orchestration-notice")
                }

                ForEach(AgentFollowUpText.PromptSlim.allCases.filter { $0.value(in: s) != nil }, id: \.self) { which in
                    promptSlimRow(which, s)
                }
            } footer: {
                Text("Full Autonomy also turns on the prompt options above while it is on, without changing what you saved; Guided uses what you saved.")
            }
        }
    }

    @ViewBuilder private func promptSlimRow(_ which: AgentFollowUpText.PromptSlim, _ s: APIClient.AssistantState) -> some View {
        let on = which.value(in: s) ?? false
        let locked = which.locked(in: s)
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            SettingsSwitchRow(title: which.title, symbol: Theme.Icon.supervised, titleLines: 2,
                              accessibilityID: "followup-\(which.rawValue)", isOn: binding(on) { .promptSlim(which, $0) })
                .disabled(locked || page.saving.contains(.promptSlim(which)) || page.saving.contains(.orchestrationPolicy))
            Text(locked ? String(localized: "On with Full Autonomy. \(which.hint)") : which.hint)
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    @ViewBuilder private func followUpSection(_ s: APIClient.AssistantState) -> some View {
        if s.mainSupervisesOwnTasks != nil || s.agentTasks != nil || s.waitUntil != nil {
            Section {
                if let on = s.mainSupervisesOwnTasks {
                    SettingsSwitchRow(title: String(localized: "Main Chat Supervises Its Own Tasks"), symbol: Theme.Icon.supervised, titleLines: 2,
                                      accessibilityID: "assistant-main-supervises-own-tasks", isOn: binding(on) { .mainSupervises($0) })
                        .disabled(page.saving.contains(.mainSupervises))
                }
                if let on = s.agentTasks {
                    SettingsSwitchRow(title: String(localized: "Follow Up Every Agent Persona Starts"), symbol: Theme.Icon.agents, titleLines: 2,
                                      accessibilityID: "followup-agent-tasks", isOn: binding(on) { .agentTasks($0) })
                        .disabled(page.saving.contains(.agentTasks))
                }
                if let on = s.waitUntil {
                    SettingsSwitchRow(title: String(localized: "Let Agents Wait for External Results"), symbol: Theme.Icon.time, titleLines: 2,
                                      accessibilityID: "followup-wait-until", isOn: binding(on) { .waitUntil($0) })
                        .disabled(page.saving.contains(.waitUntil))
                }
            } header: {
                Text("Follow-up [Agent Follow-Up]")
            } footer: {
                Text("These follow-up and waiting options are off by default. With main-chat supervision off, the background supervisor follows up tasks Persona hands out. Following every Agent also covers Agents started outside the main chat and uses extra model calls. Allowing durable waits lets an opted-in execution Agent yield on an external condition instead of polling.")
            }
        }
    }

    @ViewBuilder private func digestSection(_ s: APIClient.AssistantState) -> some View {
        if let on = s.supervisionDigestEnabled {
            Section {
                SettingsSwitchRow(title: String(localized: "Combine Routine Supervision Reminders"), symbol: Theme.Icon.supervised, titleLines: 2,
                                  accessibilityID: "assistant-supervision-digest", isOn: binding(on) { .digestEnabled($0) })
                    .disabled(page.saving.contains(.digestEnabled))
                if on {
                    if let minutes = s.supervisionBatchMinutes {
                        menu(String(localized: "Combined Message Window"), Theme.Icon.time, id: "followup-digest-batch", value: minutes,
                             choices: AgentFollowUpText.choices(AgentFollowUpText.digestMinutePresets, current: minutes), custom: .digestBatch,
                             saving: page.saving.contains(.digestBatch)) { AgentFollowUpText.minutes($0) } change: { .digestBatch($0) }
                    }
                    if let minutes = s.supervisionTodoIntervalMinutes {
                        menu(String(localized: "Minimum Gap for the Same Task"), Theme.Icon.time, id: "followup-digest-todo-interval", value: minutes,
                             choices: AgentFollowUpText.choices(AgentFollowUpText.digestMinutePresets, current: minutes), custom: .digestTodoInterval,
                             saving: page.saving.contains(.digestTodoInterval)) { AgentFollowUpText.minutes($0) } change: { .digestTodoInterval($0) }
                    }
                    if let minutes = s.supervisionDedupWindowMinutes {
                        menu(String(localized: "Similar Reminder Dedup Window"), Theme.Icon.time, id: "followup-digest-dedup", value: minutes,
                             choices: AgentFollowUpText.choices(AgentFollowUpText.digestMinutePresets, current: minutes), custom: .digestDedupWindow,
                             saving: page.saving.contains(.digestDedupWindow)) { AgentFollowUpText.minutes($0) } change: { .digestDedupWindow($0) }
                    }
                }
            } header: {
                Text("Routine reminders [Agent Follow-Up]")
            } footer: {
                Text("Off by default. Only routine progress waits for one combined message. Completed work, acceptance, settled Agent replies, parked-time reminders, decisions, failures and uncertain urgency still wake the supervisor at once. Times are whole minutes from 0 to 1440.")
            }
        }
    }

    @ViewBuilder private func tidyingSection(_ s: APIClient.AssistantState) -> some View {
        if s.idleCloseHours != nil || s.archiveClosedDays != nil {
            Section {
                if let hours = s.idleCloseHours {
                    menu(String(localized: "Stop Idle Agents After"), Theme.Icon.stopIdle, id: "followup-idle-close", value: hours,
                         choices: AgentFollowUpText.choices(AgentFollowUpText.idlePresets, current: hours), custom: .idleHours,
                         saving: page.saving.contains(.idleHours)) { AgentFollowUpText.hours($0, never: String(localized: "Never [Agent Follow-Up stop]")) } change: { .idleHours($0) }
                }
                if let days = s.archiveClosedDays {
                    menu(String(localized: "Archive Closed Sessions After"), Theme.Icon.archive, id: "followup-archive-closed", value: days,
                         choices: AgentFollowUpText.choices(AgentFollowUpText.archivePresets, current: days), custom: .archiveDays,
                         saving: page.saving.contains(.archiveDays)) { AgentFollowUpText.days($0, never: String(localized: "Never [Agent Follow-Up archive]")) } change: { .archiveDays($0) }
                }
            } header: {
                Text("Tidying up [Agent Follow-Up]")
            } footer: {
                Text("By default an idle Agent stops after 12 hours and keeps its terminal (Close ended terminals closes it too), and a closed session with no open task moves to Archived after 3 idle days.")
            }
        }
    }

    /// Closing an Agent's terminal when its session ends (#10355): off by default, only from a hub that has it.
    @ViewBuilder private func terminalsSection(_ s: APIClient.AssistantState) -> some View {
        if let on = s.herdrTerminalReclaim {
            Section {
                SettingsSwitchRow(title: String(localized: "Automatically Reclaim Stopped Agent Terminals"), symbol: Theme.Icon.closeTab, titleLines: 2,
                                  accessibilityID: "followup-herdr-terminal-reclaim", isOn: binding(on) { .herdrTerminalReclaim($0) })
                    .disabled(page.saving.contains(.herdrTerminalReclaim))
                if on, let minutes = s.herdrTerminalGraceMinutes {
                    menu(String(localized: "Terminal Reclaim Grace Period"), Theme.Icon.time, id: "followup-herdr-terminal-grace", value: minutes,
                         choices: AgentFollowUpText.choices([5, 15, 30, 60, 120], current: minutes), custom: .herdrTerminalGrace,
                         saving: page.saving.contains(.herdrTerminalGrace)) { AgentFollowUpText.minutes($0) } change: { .herdrTerminalGrace($0) }
                }
            }
        }
        if let on = s.closeEndedTerminals {
            Section {
                SettingsSwitchRow(title: String(localized: "Close an Agent's Terminal When It Ends"), symbol: Theme.Icon.closeTab, titleLines: 2,
                                  accessibilityID: "followup-close-ended-terminals", isOn: binding(on) { .closeEndedTerminals($0) })
                    .disabled(page.saving.contains(.closeEndedTerminals))
            } header: {
                Text("Terminals [Agent Follow-Up]")
            } footer: {
                Text("Off by default. When an Agent Persona started is done, cancelled or quits, its terminal tab closes too. Busy Agents and terminals you opened yourself are never closed; the conversation is kept and can be resumed.")
            }
        }
    }

    @ViewBuilder private func namesSection(_ s: APIClient.AssistantState) -> some View {
        let on = s.agentAutoNaming ?? false, limit = s.agentAutoNamingMax ?? 1, every = s.agentAutoNamingIntervalHours ?? 0
        Section {
            SettingsSwitchRow(title: String(localized: "Fix Unhelpful Session Names"), symbol: Theme.Icon.autoName, titleLines: 2,
                              accessibilityID: "followup-auto-naming", isOn: binding(on) { .naming($0) })
                .disabled(page.saving.contains(.naming))
            if on {
                menu(String(localized: "Name Changes per Session"), Theme.Icon.edit, id: "followup-naming-max", value: limit,
                     choices: AgentFollowUpText.choices(AgentFollowUpText.namePresets, current: limit), custom: .namingMax,
                     saving: page.saving.contains(.namingMax)) { AgentFollowUpText.names($0) } change: { .namingMax($0) }
                SettingsSwitchRow(title: String(localized: "Update Names Regularly"), symbol: Theme.Icon.recurring, titleLines: 2,
                                  accessibilityID: "followup-naming-periodic",
                                  isOn: binding(every != 0) { .namingInterval($0 ? 24 : 0) })
                    .disabled(page.saving.contains(.namingInterval))
                if every != 0 {
                    menu(String(localized: "Update Every"), Theme.Icon.time, id: "followup-naming-interval", value: every,
                         choices: AgentFollowUpText.choices(AgentFollowUpText.intervalPresets, current: every), custom: .namingInterval,
                         saving: page.saving.contains(.namingInterval)) { AgentFollowUpText.hours($0, never: "") } change: { .namingInterval($0) }
                }
            }
        } header: {
            Text("Session names [Agent Follow-Up]")
        } footer: {
            if on && every != 0 && limit == 1 {
                Text("Raise Name Changes per Session above 1 so regular updates can rename a session.")
                    .foregroundStyle(Theme.cautionText)
            } else {
                Text("On by default: only clearly unusable names are fixed, once per session, with your information sorting model. Names you set are never replaced. Regular updates come only after new output and count toward the limit.")
            }
        }
    }

    // MARK: Parts

    private func binding(_ value: Bool, _ change: @escaping (Bool) -> AgentFollowUpModel.Change) -> Binding<Bool> {
        Binding(get: { value }, set: { v in Task { await page.set(change(v)) } })
    }

    /// A row with a menu of values: the presets, the current one if set elsewhere, and Custom….
    private func menu(_ title: String, _ symbol: String, id: String, value: Int, choices: [Int], custom kind: Custom.Kind, saving: Bool,
                      text: @escaping (Int) -> String, change: @escaping (Int) -> AgentFollowUpModel.Change) -> some View {
        Picker(selection: Binding(get: { value }, set: { v in
            if v == Self.customTag {
                typed = ""
                custom = Custom(kind: kind)
            } else if v != value {
                Task { await page.set(change(v)) }
            }
        })) {
            ForEach(choices, id: \.self) { n in Text(text(n)).lineLimit(1).tag(n) }
            Text("Custom… [Agent Follow-Up]").lineLimit(1).tag(Self.customTag)
        } label: {
            Label { Text(title).lineLimit(2) } icon: { ThemedIcon(symbol) }
        }
        .pickerStyle(.menu)
        .disabled(saving)
        .accessibilityIdentifier(id)
    }
}
