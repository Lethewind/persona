import PersonaKit
import PersonaModuleAPI
import PhotosUI
import SwiftUI
import PersonaWire

/// Start a session inside an existing space (a new herdr tab next to the other agents).
nonisolated struct SpacePreset {
    /// The machine id, or "group|id" for another group of hubs (`MachineRef.path`).
    var machineID: String
    var cwd: String
    var workspaceID: String
    var spaceName: String
    /// Workspace IDs belong to their host; nil keeps directory-only and legacy starts on the machine's default.
    var host: String? = nil

    /// A new tab in the space `s` is in, whose sessions are `space`: `s`'s machine, folder and workspace, on the space's host
    /// (`NodeMenu.host(of:)`), not the kind of a conversation that joined the workspace (#24961).
    static func newTab(at s: Session, in space: [Session]) -> Self? {
        guard let ws = s.spaceID else { return nil }
        return Self(machineID: s.machineRef.path, cwd: s.cwd, workspaceID: ws, spaceName: s.spaceName ?? "", host: NodeMenu.host(of: space))
    }

    static func destination(preset: Self?, workspace: HostWorkspace?) -> Self? {
        preset ?? workspace?.preset
    }

    /// The same directory can switch between joining a host workspace and offering an independent Git worktree.
    static func repositoryLookupKey(machineID: String, cwd: String, online: Bool, destination: Self?) -> [String] {
        [machineID, cwd, String(online)] + (destination.map { ["workspace", $0.workspaceID, $0.host ?? ""] } ?? ["directory"])
    }
}

/// A project heading can preselect a folder in the ordinary New Agent form.
nonisolated struct AgentProjectFolder: Identifiable, Hashable, Sendable {
    var machine: MachineRef
    var cwd: String
    var qualifier: String?
    var id: Self { self }

    static func parentLabel(_ folder: String, home: String?) -> String? {
        func separator(_ char: Character) -> Bool { char == "/" || char == "\\" }
        func withoutTrailingSeparators(_ value: String) -> Substring {
            var path = value[...]
            while let last = path.last, separator(last) { path = path.dropLast() }
            return path
        }
        let path = withoutTrailingSeparators(folder)
        guard let split = path.lastIndex(where: separator) else { return nil }
        let prefix = path[..<split]
        let driveRoot = prefix.count == 2 && prefix.last == ":"
        let parent = String(path[..<(split == path.startIndex || driveRoot ? path.index(after: split) : split)])
        let homePath = String(withoutTrailingSeparators(home ?? ""))
        guard !homePath.isEmpty else { return parent }
        let windows = folder.contains("\\") || path.dropFirst().first == ":"
        let a = windows ? parent.lowercased() : parent
        let b = windows ? homePath.lowercased() : homePath
        if a == b { return "~" }
        let tail = parent.dropFirst(homePath.count)
        return a.hasPrefix(b) && tail.first.map(separator) == true ? "~" + tail : parent
    }
}

/// Pick a machine, a project directory and a launcher (model), optionally with a first message.
struct NewChatView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var initialPrompt = ""
    var preset: SpacePreset?
    var projectFolder: AgentProjectFolder? = nil
    var todoID: String? = nil
    /// A todo handed to a new Agent (TodoHandoffSheet): the todo's context block goes ahead of the first message, the
    /// session is named after the todo, and only the todo's hub's machines are offered.
    var contextBlock: String? = nil
    /// A message forwarded to a new Agent (#3807), or several together (#3838): its card over the first message, which
    /// carries it as `contextBlock`, and the pictures it had, attached.
    var forwarded: [ContextRef] = []
    /// One card's icon: a forward's, or an Inbox item's when Hand to AI starts the Agent with it (#5933).
    var forwardedIcon = Theme.Icon.forwardMessage
    var forwardedImages: [UIImage] = []
    var nameHint: String? = nil
    var onlyGroup: String? = nil
    var exhaustedAccount: AgyAccountChoice? = nil
    #if os(iOS)
    /// A hand-off follows the item's assistant even if another one is in front.
    var inboxMachine: (@MainActor (Machine) -> Bool)? = nil
    #endif
    /// An inbox hand-off follows the ordinary first message's outbox delivery. The message is nil when the local send
    /// rejected it; Codex keeps its existing start-accepted path and does not use this callback.
    var onFirstMessage: ((Session, PendingMessage?) -> Void)? = nil
    var onStarted: (Session) -> Void

    @AppStorage("newChat.machine") private var machineID = ""
    @State private var cwd = ""
    /// The folder was picked on this sheet (a row, the browser, a card, a workspace), not filled in from the last start: a
    /// start in Claude's desktop app with none goes to the app's scratch folder (`desktopScratch`, #5480).
    @State private var cwdPicked = false
    @State private var projectApplied = false
    /// Where browsing starts for a start in the desktop app: the folder holding the app's projects on this computer
    /// (`DesktopStart.projectsFolder`), worked out when the computer or the launcher changes, not as the sheet draws.
    @State private var desktopProjects = ""
    @State private var launcher = ""
    @State private var agyProfiles: AgyProfilesModel?
    @State private var chosenAccount: AgyAccountChoice?
    @State private var changedComputer = false
    @State private var recoveringAccount = false
    @State private var unifiedModels = false
    @State private var defaultLauncher = ""
    /// Model Settings › New Agent's model: what runs with no pick when its launcher does.
    @State private var configuredModel = ""
    @State private var configuredOrchestrator: OrchestratorConfig? = nil
    @State private var orchestrator: OrchestratorConfig? = nil
    @State private var mode = ""   // "" = whatever the launcher uses
    /// The mode picked for a launcher that takes its own modes, not Claude Code's (`StartModes.limited`: Paseo's Grok,
    /// OpenCode or Codex): Allow Everything or its own, picked on this sheet and never remembered. The remembered `mode`
    /// is Claude Code's and never goes to such a start (#8144, #8261).
    @State private var providerMode = ""
    /// The thinking effort picked for such a launcher, one its model lists: picked here and never remembered either, so
    /// the remembered `effort` stays Claude Code's (#8261).
    @State private var providerEffort = ""
    @State private var effort = ""
    /// Claude Code's ultracode for this start (#1307): off each time the sheet opens and never saved, unlike the effort
    /// (no choice carries over, the server's rule); only an explicit on is sent.
    @State private var ultracode = false
    @State private var prompt = ""
    @State private var tabName = ""
    @State private var launchers: [Launcher] = []
    /// The active model profile's Agent presets on this computer, and the preset whose fields are still intact.
    @State private var tiers: [AgentPreset] = []
    @State private var profile: AgentPresetProfile?
    @State private var pickedTier: AgentPreset?
    /// A picked preset is waiting for its launcher's model list before Start can validate its model and effort.
    @State private var presetLoading = false
    /// The models of the launcher that will run (`runLauncher`) and the IDs typed for it before (#1644). `pickedModel`
    /// "": the default; an ID the list doesn't have (typed) stays picked when the list comes.
    @State private var modelList = LauncherModelsModel()
    @State private var pickedModel = ""
    /// "Enter Model ID…" while the list couldn't be read.
    @State private var typingModel = false
    @State private var recent: [RecentDir] = []
    @State private var loading = false
    /// Machine whose saved defaults were applied; `.task` re-runs when a pushed picker pops, which must not clobber picks.
    @State private var defaultsFor = ""
    /// Machine the directories, launchers and picks on screen belong to (cleared for another one); "" before the first.
    @State private var shownFor = ""
    /// Group whose New Agent model (`unifiedModels`, `defaultLauncher`, `configuredModel`) is loaded; nil: none yet.
    /// Each group's hub has its own model configuration.
    @State private var purposeGroup: String?
    @State private var starting = false
    @State private var error: String?
    @State private var workspaceCatalog = WorkspaceCatalog()
    /// The selected computer's workspaces New Agent offers, by project (#7259): derived when the computer or the catalog
    /// changes, not as the form draws.
    @State private var workspaceGroups: [WorkspaceStart.Group] = []
    @State private var pickedWorkspace: HostWorkspace?
    @State private var childSource: HostWorkspace?
    /// The picked folder's repository, as its computer says (#6115); nil: not in one, or it cannot say.
    @State private var repo: WorktreeStatus?
    /// Start the agent in a new worktree of `repo`; off each time the sheet opens.
    @State private var inWorktree = false
    /// The worktree's branch as typed; "": the one the computer picks.
    @State private var worktreeBranch = ""
    /// Photos and files for the first message (#2321), and the pickers that add them.
    @State private var attachments = NewAgentAttachments()
    /// The forwarded pictures are attached once, not again each time the form appears.
    @State private var forwardedAttached = false
    @State private var photoPicks: [PhotosPickerItem] = []
    @State private var showPhotos = false
    @State private var showCamera = false
    @State private var showFiles = false
    @FocusState private var promptFocused: Bool
    /// Bumped by a card (#2134): First Message is scrolled to and focused.
    @State private var promptRequests = 0
    private static let promptRow = "newChat.firstMessage"
    /// The recent setup last tapped (#2134): marked while the form still holds what it filled in.
    @State private var pickedRecent: RecentSetup?
    /// A tapped card whose machine's launchers and directories are not in yet: filled in with them (`loadMachine`).
    @State private var pendingFill: RecentSetupCard.Fill?
    /// A model to pick once `loadModels` moves to its launcher's list, which starts each launcher over from the default.
    @State private var restoredModel: RestoredModel?
    #if DEBUG
    @State private var debugLaunchers = false
    @State private var debugAttached = false
    #endif

    /// `machineID` is what is remembered: the machine id, "group|id" for another group of hubs (`MachineRef.path`).
    private var ref: MachineRef { MachineRef(path: machineID) }
    private var machine: Machine? {
        let selected = model.machine(ref)
        #if os(iOS)
        if let inboxMachine, let selected, !inboxMachine(selected) { return nil }
        #endif
        return selected
    }
    private var targetPreset: SpacePreset? { SpacePreset.destination(preset: preset, workspace: pickedWorkspace) }

    /// The launcher that will run: the one picked, or Model Settings'.
    private var runLauncher: String { launcher.isEmpty && unifiedModels ? defaultLauncher : launcher }
    /// 「默认：jv_strong · glm-5」: what runs with no pick, as the machine's launchers say (#2455), else Model Settings'.
    private var defaultLabel: String {
        model.launcherDefaults[ref]?.label
            ?? LauncherDefault(provider: defaultLauncher.isEmpty ? nil : "launcher." + defaultLauncher, model: configuredModel).label
            ?? String(localized: "Use Model Configuration")
    }

    /// Why the launcher that will run is grayed out on this computer (#1643); nil when it is not.
    private var runBlock: LauncherBlock? { launchers.first(where: { $0.name == runLauncher })?.block }

    /// The launcher runs Codex: it starts with its first message (Codex makes the thread then) and the start waits for it.
    private var codex: Bool { launchers.first(where: { $0.name == runLauncher })?.isCodex == true }
    /// The launcher starts omp natively (`Launcher.startsOmp`, docs/integrations/omp.md "Starting from the apps"): no modes,
    /// effort or ultracode (`StartModes`), the model picked for it if any (#11964), and its first message goes with the
    /// start, which the node types into omp's command; sent afterwards, a message to an omp whose extension has not
    /// connected yet is refused, and the first message would be lost.
    private var omp: Bool { runEntry?.startsOmp == true }
    /// The first message goes with the start, as text only: a Codex's or an omp's.
    private var inlineFirst: Bool { codex || omp }

    /// A Codex this computer opens only with its first message (an older computer); a newer one opens it waiting for
    /// one, sent later here or typed in its terminal (docs/integrations/codex.md「Starting without a first message」).
    private var codexNeedsFirst: Bool { launchers.first(where: { $0.name == runLauncher })?.needsFirstMessage == true }
    /// The launcher that will run starts the session in Claude's desktop app (#5480).
    private var desktopStart: Bool { launchers.first(where: { $0.name == runLauncher })?.startsInDesktopApp == true }
    /// That start goes to the app's scratch folder: no folder picked here (nor a space's).
    private var desktopScratch: Bool { desktopStart && !cwdPicked && targetPreset == nil }

    /// The list for `runLauncher`; nil: none to pick (not loaded, an older hub).
    private var modelHost: String? {
        if let host = targetPreset?.host, !host.isEmpty { return host }
        return runEntry?.startsOmp == true ? machine?.defaultStartHost : nil
    }
    private var modelKey: String { modelList.catalogKey(ref, launcher: runLauncher, host: modelHost) }
    private var models: LauncherModels? { modelList.key == modelKey ? modelList.list : nil }
    private var modelsLoading: Bool { modelList.key == modelKey && modelList.loading }
    private var modelsError: String? { modelList.key == modelKey ? modelList.error : nil }

    private var followsModelSettings: Bool {
        unifiedModels && runLauncher == defaultLauncher && (launcher.isEmpty || runEntry?.startsOmp != true)
    }

    private var startModelChoice: LauncherModelChoice {
        return LauncherModelChoice(list: models ?? LauncherModels(agent: startAgent, models: []),
                                   picked: pickedModel, configured: followsModelSettings ? configuredModel : "",
                                   presetDefault: pickedTier != nil, startLauncher: runEntry,
                                   startsInOmpModelHost: machine?.supportsOmpStartModel(host: targetPreset?.host) == true)
    }
    private var modelChoice: LauncherModelChoice? { models == nil ? nil : startModelChoice }

    private var activeOrchestratorModelID: String {
        let picked = pickedModel.trimmingCharacters(in: .whitespacesAndNewlines)
        if !picked.isEmpty { return picked }
        if followsModelSettings && !configuredModel.isEmpty { return configuredModel }
        return models?.models.first(where: \.isDefault)?.id ?? ""
    }

    private var isOrchestratorActive: Bool {
        startAgent == "agy" && OrchestratorModelLogic.isOrchestratorModelID(activeOrchestratorModelID)
    }

    private var sentOrchestrator: OrchestratorConfig? {
        isOrchestratorActive ? orchestrator?.normalized() : nil
    }

    private var orchestratorDefaults: OrchestratorConfig? {
        OrchestratorModelLogic.resolveRoleDefaults(
            models: models?.models ?? [],
            selectedModel: activeOrchestratorModelID,
            inherited: followsModelSettings ? (configuredOrchestrator ?? model.launcherDefaults[ref]?.orchestrator) : nil,
            localDefault: models?.localDefault?.orchestrator
        )
    }

    private var orchestratorValidationProblems: [String] {
        guard isOrchestratorActive else { return [] }
        return OrchestratorModelLogic.validationProblems(
            for: orchestrator,
            selectedModel: activeOrchestratorModelID,
            models: models?.models ?? []
        )
    }

    /// Whether this preset needs its model list to check what a start can pass on.
    private func presetNeedsList(_ tier: AgentPreset?) -> Bool {
        guard let tier else { return false }
        return tier.model?.isEmpty == false || tier.effort?.isEmpty == false
    }

    /// Start waits rather than losing or validating a preset against the launcher's previous model list.
    private var presetNeedsModels: Bool {
        presetNeedsList(pickedTier) && (presetLoading || modelsLoading)
    }

    /// The effort the corresponding start path sends, used to explain a preset field that cannot run.
    private var presetSentEffort: String? {
        if isOrchestratorActive { return nil }
        if codex { return listsModes ? providerEffortSent : nil }
        return usesProviderEffort ? providerEffortSent : (effort.isEmpty ? nil : effort)
    }

    /// What of the picked preset this start would leave out, once its own model-list request has settled. A missing or
    /// failed list does not hide the explanation: it is based on the same fields the start actually sends.
    private var presetProblem: String? {
        guard let tier = pickedTier, !presetNeedsModels else { return nil }
        var omitted: [String] = []
        if let id = tier.model, !id.isEmpty, sentModel != id {
            omitted.append(String(localized: "Model \(id) [Agent Preset Compatibility]"))
        }
        if let id = tier.effort, !id.isEmpty, presetSentEffort != id {
            omitted.append(String(localized: "Effort \(id) [Agent Preset Compatibility]"))
        }
        if let tierOrch = tier.orchestrator?.normalized(), (!isOrchestratorActive || sentOrchestrator != tierOrch) {
            omitted.append(String(localized: "Orchestrator [Agent Preset Compatibility]"))
        }
        guard !omitted.isEmpty else { return nil }
        return String(localized: "Not used here: \(omitted.joined(separator: " · ")). The launcher or model's own settings apply. [Agent Preset Compatibility]")
    }

    /// A launcher that accepts a typed ID can still be used after a catalog error.
    private var typesWithoutList: Bool { modelsError != nil && startModelChoice.takesTyped }

    /// The `model` the start sends: the pick (from the list or typed), or an ID typed while the list couldn't be read.
    private var sentModel: String? {
        if let c = modelChoice { return c.sent }
        return typesWithoutList && ModelID.isValid(pickedModel) ? pickedModel : nil
    }

    /// The efforts the model that will run takes: rendered directly from server-supplied `effort_options` / `effort_rule`
    /// when present, otherwise falling back to legacy launcher rules (`StartModes.efforts`).
    private var effortOptions: [SessionModes.Option] {
        StartModes.efforts(
            known: modelChoice?.efforts,
            for: runEntry,
            rule: modelChoice?.effortRule,
            serverSupplied: modelChoice?.hasServerEffortOptions == true
        )
    }

    /// The launcher that will run, as this computer lists it; nil before its launchers are in.
    private var runEntry: Launcher? { launchers.first(where: { $0.name == runLauncher }) }
    /// What the picked launcher is called (Paseo's "Grok" for `grok`, #8261): its title, else its name.
    private var launcherTitle: String { launchers.first(where: { $0.name == launcher })?.title ?? launcher }
    /// It takes its own modes, not Claude Code's: it lists them (#8261), or it is a Paseo provider other than Claude Code
    /// and Codex on an older computer (#8144). Use Launcher's and, where it has one, Allow Everything, picked in
    /// `providerMode`; only the efforts its model lists, picked in `providerEffort`.
    private var limitedModes: Bool { StartModes.limited(runEntry) }
    /// Effort is scoped to the current sheet (`providerEffort`, never saved over Claude's remembered effort): either a
    /// limited-mode launcher or one whose catalog declares a non-"any" `effort_rule` ("listed" or "none").
    private var usesProviderEffort: Bool {
        limitedModes || modelChoice?.effortRule == "listed" || modelChoice?.effortRule == "none"
    }
    /// The launcher lists the modes a start on it takes (#8261): a Codex of Paseo's takes them too, and its chat can
    /// switch between them, which the footer says.
    private var listsModes: Bool { StartModes.listed(runEntry) != nil }
    /// The mode the picker shows and the start sends: Claude Code's remembered one, or the limited launcher's own pick.
    private var startMode: String { limitedModes ? providerMode : mode }
    /// There is a mode to pick besides the launcher's own (none for a launcher whose own approval is all it lists).
    private var offersModes: Bool { !StartModes.modes(for: runEntry).isEmpty }
    /// Permissions & Thinking is shown: Claude Code's modes and efforts, or a limited launcher's that has a choice to
    /// make; never a Codex that lists no modes, which keeps its own.
    private var modesShown: Bool { (!codex || listsModes) && (offersModes || (!isOrchestratorActive && !effortOptions.isEmpty) || ultracodeShown) }
    /// The effort a limited launcher's start sends: its pick, when its model lists it.
    private var providerEffortSent: String? {
        guard !isOrchestratorActive else { return nil }
        return providerEffort.isEmpty || !effortOptions.contains(where: { $0.id == providerEffort }) ? nil : providerEffort
    }

    /// What the launcher that will run starts: its model list's agent, else the launcher's; Claude Code by default.
    private var startAgent: String {
        if let a = models?.agent, !a.isEmpty { return a }
        guard let l = launchers.first(where: { $0.name == runLauncher }) else { return "claude" }
        if l.baseURL == "(traex)" { return "traex" }
        if l.startsOmp || l.runtimeAgent == "omp" { return "omp" }
        return l.agent.flatMap { $0.isEmpty ? nil : $0 } ?? "claude"
    }

    /// The ultracode row (#1307): Claude Code whose effort can be set here, on a hub that has the switch.
    private var ultracodeShown: Bool {
        !codex && !isOrchestratorActive && !effortOptions.isEmpty && Ultracode.startOffered(features: model.features(ref.group), agent: startAgent)
    }

    /// Why this computer can't start with it (its Claude Code is known to be too old); nil when it can.
    private var ultracodeBlocked: String? { ultracodeShown ? Ultracode.startBlocked(claudeVersion: machine?.claudeVersion) : nil }

    private var promptHint: String {
        if codexNeedsFirst { return String(localized: "What should Codex do? (Required: Codex starts a session only after the first message)") }
        if codex { return String(localized: "What should Codex do? (Optional: you can also send it later, here or in its terminal)") }
        // Claude only for Claude Code: a Paseo provider such as Grok, TRAE CLI or a runtime's agent is just the agent (#8144).
        if startAgent != "claude" { return String(localized: "What should the agent do? (Optional)") }
        return String(localized: "What should Claude do? (Optional)")
    }

    /// Permissions & Thinking's footer while no mode is picked. A limited launcher is told as it is: its own approval
    /// unless Allow Everything. One that lists its modes (#8261) can be switched in the chat later, which it says; one
    /// from an older computer promises nothing about that, its mode can't be changed in the chat there (#8144). No words
    /// where there is no mode to pick.
    private var modesFooter: String {
        if listsModes { return offersModes ? String(localized: "This agent uses its own approval settings unless you choose Allow Everything. You can switch in the chat later.") : "" }
        if limitedModes { return String(localized: "This agent uses its own approval settings unless you choose Allow Everything.") }
        return effortOptions.isEmpty ? String(localized: "This model's thinking effort can't be changed. You can change the permission mode anytime in the chat.")
            : String(localized: "You can change the permission mode and thinking effort anytime in the chat.")
    }

    private var readinessInput: NewAgentStart.ReadinessInput {
        let currentMachine = machine
        let online = currentMachine?.online == true
        return NewAgentStart.ReadinessInput(
            hasMachine: currentMachine != nil,
            machineOnline: online,
            hasPreset: preset != nil,
            hasMachinesShown: currentMachine != nil || !machinesShown.isEmpty,
            hasOnlineMachine: online || machinesShown.contains(where: \.online),
            defaultsLoaded: defaultsFor == machineID,
            loading: loading,
            starting: starting,
            presetNeedsModels: presetNeedsModels,
            cwd: cwd,
            desktopScratch: desktopScratch,
            launcher: launcher,
            unifiedModels: unifiedModels,
            hasLaunchers: !launchers.isEmpty,
            codexNeedsMessage: codexNeedsMessage,
            orchestratorProblem: orchestratorValidationProblems.first,
            attachmentsHold: attachmentsHold
        )
    }

    /// First condition holding Start Chat back; nil when ready or actively starting.
    private var startBlocker: NewAgentStart.StartBlocker? {
        if let blocker = NewAgentStart.startBlocker(readinessInput) { return blocker }
        guard needsAccount else { return nil }
        return .init(kind: .launcherMissing, message: String(localized: "Choose an Antigravity account on this computer."))
    }

    private var excludedLauncher: String? {
        exhaustedAccount?.machine == ref ? exhaustedAccount?.launcher : nil
    }

    private var needsAccount: Bool {
        let useMachineDefault = launcher.isEmpty && unifiedModels && !AgyAccountChoice.matches(runLauncher)
        let resolved = useMachineDefault ? model.launcherDefaults[ref]?.launcher ?? runLauncher : runLauncher
        return AgyAccountChoice.requiresPick(on: ref, changedComputer: changedComputer, launcher: launcher,
                                             resolved: resolved, choice: chosenAccount, exhausted: exhaustedAccount,
                                             accounts: agyProfiles?.accounts)
    }

    /// Nothing missing for Start Chat, and the machine's own launchers, directories, and preset models are ready.
    private var ready: Bool { !starting && startBlocker == nil }

    private var codexNeedsMessage: Bool {
        codexNeedsFirst && contextBlock == nil && prompt.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    /// What the attachments hold the start back for (a Codex launcher, uploads still going); nil: nothing.
    private var attachmentsHold: String? {
        FirstMessage.hold(codex: codex, omp: omp, attached: !attachments.isEmpty, uploading: attachments.uploading)
    }

    /// Why Start Chat is greyed out, the first thing missing in `ready`'s order; nil when ready or actively starting.
    private var notReadyReason: String? { startBlocker?.message }

    private var startingLabel: String {
        let name = machine?.name ?? ""
        return codex ? String(localized: "Starting Codex on \(name)…") : String(localized: "Starting on \(name)…")
    }

    @ViewBuilder private var promptField: some View {
        TextField(promptHint, text: $prompt, axis: .vertical)
            .lineLimit(3...10)
    }

    var body: some View {
        NavigationStack {
            // Only to bring First Message on screen for a card (#2134); the form inside keeps its indentation.
            ScrollViewReader { proxy in
            Form {
                if let preset {
                    Section {
                        Label(preset.spaceName, systemImage: Theme.Icon.spaceFilled)
                        Text(Fmt.path(preset.cwd, home: machine?.home)).font(Theme.Font.code).foregroundStyle(.secondary)
                    } header: { Text("Join Space") } footer: {
                        Text(String(localized: "workspace.joinHelp", defaultValue: "Opens a new tab in the selected workspace."))
                    }
                } else {
                if !recentCards.isEmpty {
                    Section {
                        ForEach(Array(recentCards.enumerated()), id: \.element.card.setup) { i, c in
                            RecentSetupRow(card: c.card, machine: c.machine, picked: showsPicked(c.card.setup),
                                           pick: { pickRecent(c.card) },
                                           remove: { recents.remove(c.card.setup) },
                                           clear: { recents.clear() })
                                .accessibilityIdentifier("newChat.recent.\(i)")
                        }
                    } header: { Text("Recent") }
                }
                Section {
                    ScrollView(.horizontal, showsIndicators: false) {
                        HStack(spacing: Theme.Space.m) {
                            ForEach(machinesShown, id: \.ref) { m in machineCard(m) }
                        }
                        .padding(.vertical, Theme.Space.xs)
                    }
                    .listRowInsets(EdgeInsets(top: Theme.Space.s, leading: Theme.Space.page, bottom: Theme.Space.s, trailing: Theme.Space.page))
                } header: { Text("Machines") }

                if !workspaceGroups.isEmpty || pickedWorkspace != nil {
                    Section {
                        NavigationLink {
                            WorkspaceStartPicker(groups: workspaceGroups, selectedKey: pickedWorkspace?.key, home: machine?.home) { picked in
                                pickedWorkspace = picked
                                if let picked { cwd = picked.cwd; cwdPicked = true }
                            }
                        } label: {
                            LabeledContent(String(localized: "workspace.start", defaultValue: "Workspace"),
                                           value: pickedWorkspace.map(WorkspaceStart.title) ?? String(localized: "workspace.useDirectory", defaultValue: "Choose by Folder"))
                        }
                        .accessibilityIdentifier("newChat.workspace")
                        // A Git workspace can make a worktree first; Orca nests it under this one, Paseo has no nesting.
                        if let pickedWorkspace, WorkspaceStart.kind(pickedWorkspace) != .folder {
                            Button { childSource = pickedWorkspace } label: {
                                Label(pickedWorkspace.source == "orca" ? String(localized: "workspace.newChild", defaultValue: "New Child Worktree…")
                                                                        : String(localized: "New Worktree…"), systemImage: Theme.Icon.newWorktree)
                            }
                            .accessibilityIdentifier("newChat.newChild")
                        }
                    } footer: {
                        if let pickedWorkspace {
                            Text(WorkspaceStartRow.detail(pickedWorkspace, home: machine?.home))
                        }
                    }
                }
                if pickedWorkspace == nil {
                Section {
                    NavigationLink {
                        DirectoryBrowser(ref: ref, start: desktopScratch ? desktopProjects : cwd, newFolder: desktopStart) { picked in
                            cwd = picked
                            cwdPicked = true
                        }
                    } label: {
                        HStack {
                            ThemedIcon(Theme.Icon.folderFilled).foregroundStyle(Theme.accent)
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                if desktopScratch {
                                    Text("Temporary Session").font(Theme.Font.heading)
                                    Text(codex ? String(localized: "Among the Codex App's chats in no project") : String(localized: "Grouped together in the Claude app's sidebar"))
                                        .font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                                } else {
                                    Text(cwd.isEmpty ? String(localized: "Choose Directory") : (cwd as NSString).lastPathComponent).font(Theme.Font.heading)
                                    if !cwd.isEmpty {
                                        Text(Fmt.path(cwd, home: machine?.home)).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1).truncationMode(.head)
                                    }
                                }
                            }
                        }
                    }
                    .accessibilityIdentifier("newChat.directory")
                    if desktopStart, !desktopScratch, targetPreset == nil {
                        Button {
                            cwdPicked = false
                            Haptics.tap()
                        } label: { Label("Use a Temporary Session", systemImage: Theme.Icon.temporarySession) }
                        .accessibilityIdentifier("newChat.temporarySession")
                    }
                    if !recent.isEmpty {
                        ForEach(recent.prefix(6)) { r in
                            Button {
                                cwd = r.path
                                cwdPicked = true
                                Haptics.tap()
                            } label: {
                                HStack {
                                    ThemedIcon(cwd == r.path && !desktopScratch ? Theme.Icon.successFilled : Theme.Icon.recent)
                                        .foregroundStyle(cwd == r.path && !desktopScratch ? Theme.accent : .secondary)
                                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                        Text(r.name).foregroundStyle(Color.primary)
                                        Text(Fmt.path((r.path as NSString).deletingLastPathComponent, home: machine?.home))
                                            .font(Theme.Font.label).foregroundStyle(Color.secondary).lineLimit(1).truncationMode(.head)
                                    }
                                    Spacer()
                                    Text(WhenText.text(of: r.lastUsed)).font(Theme.Font.label).foregroundStyle(Color.secondary)
                                }
                            }
                        }
                    }
                } header: { Text("Folder [Task Views 52daa7]") } footer: {
                    if desktopStart && codex {
                        Text("Starts in the Codex App. With no folder it goes where the App keeps chats in no project; a new folder is made when it starts.")
                    } else if desktopStart {
                        Text("Starts in Claude's desktop app. With no folder it goes to one temporary folder beside the app's projects; a new folder is made when it starts.")
                    }
                }
                if let repo, !repo.path.isEmpty, !desktopScratch {
                    NewAgentWorktreeSection(repo: repo, on: $inWorktree, branch: $worktreeBranch,
                                            suggested: AgentWorktree.branch(nameHint: worktreeNameHint), home: machine?.home)
                }
                }
                }

                Section {
                    if !tiers.isEmpty {
                        NavigationLink {
                            AgentPresetPicker(tiers: tiers, profile: profile, launchers: launchers, picked: pickedTier, onPick: pickTier)
                        } label: {
                            Label {
                                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                    Text(pickedTier.map { String(localized: "Preset \($0.name)") } ?? String(localized: "Preset"))
                                        .font(Theme.Font.heading).foregroundStyle(Color.primary)
                                    if let profile {
                                        Text(profile.name).font(Theme.Font.label).foregroundStyle(Color.secondary).lineLimit(1)
                                    }
                                }
                            } icon: {
                                ThemedIcon(Theme.Icon.model).foregroundStyle(Theme.accent)
                            }
                        }
                        .accessibilityIdentifier("newChat.preset")
                    }
                    NavigationLink {
                        launcherPicker
                    } label: {
                        HStack {
                            ThemedIcon(Theme.Icon.model).foregroundStyle(Theme.accent)
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                HStack(spacing: Theme.Space.sm) {
                                    Text(needsAccount ? String(localized: "Choose an account") : (launcher.isEmpty ? (unifiedModels ? defaultLabel : String(localized: "Choose Launcher")) : launcherTitle))
                                        .font(Theme.Font.heading.monospaced()).lineLimit(1)
                                    // A pick over the default is for this start only.
                                    if unifiedModels, !launcher.isEmpty, !needsAccount { Chip(text: String(localized: "Just Once")) }
                                }
                                if !needsAccount, let l = launchers.first(where: { $0.name == launcher }), let m = l.model, !m.isEmpty {
                                    Text(m).font(Theme.Font.label).foregroundStyle(.secondary)
                                }
                                // Picked anyway (Try Anyway), or what Default runs: still said, the start is not held back.
                                if !needsAccount, let runBlock { LauncherBlockLine(block: runBlock) }
                            }
                            Spacer()
                            if loading { ProgressView().controlSize(.small) }
                        }
                    }
                    .accessibilityIdentifier("newChat.launcher")
                    if !needsAccount && (startModelChoice.startAllowsModel || startModelChoice.showsLocked) { modelRow }
                    if isOrchestratorActive {
                        OrchestratorPickerSection(
                            value: Binding(
                                get: { orchestrator },
                                set: { next in clearPickedTier(); orchestrator = next }
                            ),
                            models: models?.models ?? [],
                            defaults: orchestratorDefaults,
                            disabled: loading || starting,
                            showHint: false,
                            accessibilityPrefix: "newChat.orchestrator"
                        )
                    }
                    if let pickedTier {
                        if let problem = presetProblem {
                            Label(problem, systemImage: Theme.Icon.error)
                                .font(Theme.Font.label).foregroundStyle(Theme.cautionText)
                                .accessibilityIdentifier("newChat.preset.problem")
                        } else {
                            let detail = pickedTier.description?.isEmpty == false ? " · \(pickedTier.description!)" : ""
                            Label(String(localized: "Preset \(pickedTier.name)") + detail, systemImage: Theme.Icon.model)
                                .font(Theme.Font.label).foregroundStyle(Color.secondary)
                                .accessibilityIdentifier("newChat.preset.picked")
                        }
                    }
                } header: {
                    let offersModels = startModelChoice.startAllowsModel && (models?.models.isEmpty == false || modelChoice?.canPick == true)
                    Text(offersModels ? String(localized: "Launcher & Model (This Time Only)") : String(localized: "Launcher (This Time Only)"))
                } footer: {
                    let about = unifiedModels ? String(localized: "Uses Model Configuration › New Agent by default. A choice here applies to this session only and doesn't change the global default.")
                        : String(localized: "Claude Code / Codex launchers from this machine. It runs in a new tab in the terminal engine.")
                    // A Paseo provider of another kind has no terminal and no /model (#8144).
                    Text(modelChoice?.canPick == true && !limitedModes ? String(localized: "\(about) Models are the same as what /model shows in the terminal.") : about)
                }

                if modesShown { // Claude Code's modes, or a limited launcher's (`StartModes`); a Codex that lists none keeps its own
                    Section {
                        if offersModes {
                            Picker(selection: limitedModes ? $providerMode : $mode) {
                                Text("Use Launcher's").tag("")
                                ForEach(StartModes.modes(for: runEntry)) { o in Label(o.title, systemImage: o.symbol).tag(o.id) }
                            } label: { Label { Text("Permission Mode") } icon: { ThemedIcon(Theme.Icon.permissions).foregroundStyle(Theme.accent) } }
                        }
                        if !isOrchestratorActive && !effortOptions.isEmpty {
                            Picker(selection: effortByHand) {
                                Text("Use Launcher's").tag("")
                                ForEach(effortOptions) { o in Label(o.title, systemImage: o.symbol).tag(o.id) }
                            } label: { Label { Text("Thinking Effort") } icon: { ThemedIcon(Theme.Icon.effort).foregroundStyle(Theme.accent) } }
                        }
                        if ultracodeShown {
                            UltracodeStartRow(on: $ultracode, blocked: ultracodeBlocked, group: ref.group)
                        }
                    } header: {
                        if offersModes { Text("Permissions & Thinking") } else { Text("Thinking Effort") }
                    } footer: {
                        // What the picked mode does as this launcher runs it (Allow Everything that can be switched back where
                        // the launcher lists its modes), else what holds with none picked.
                        let words = StartModes.detail(startMode, for: runEntry) ?? modesFooter
                        if !words.isEmpty { Text(words) }
                    }
                    .pickerStyle(.menu)
                    .tint(Theme.accent)
                }

                Section {
                    if forwarded.count == 1, let one = forwarded.first {
                        QuoteCard(heading: one.quoteHeading, icon: forwardedIcon, meta: ForwardMessage.meta(one),
                                  summary: one.forwardSummary, lines: QuoteBlock.forwardLines, tint: Theme.accent, ink: .secondary) {}
                            .accessibilityIdentifier("newChat.forward")
                    } else if !forwarded.isEmpty {
                        QuoteCard(heading: ForwardMessage.groupHeading(forwarded), icon: Theme.Icon.forwardMessage,
                                  meta: forwarded[0].extra?["machine"], summary: forwarded.map(ForwardMessage.line).joined(separator: "\n"),
                                  lines: QuoteBlock.forwardLines, tint: Theme.accent, ink: .secondary) {}
                            .accessibilityIdentifier("newChat.forward")
                    }
                    promptField
                        .focused($promptFocused)
                        .accessibilityIdentifier("newChat.prompt")
                        .id(Self.promptRow)
                    // A Codex or omp launcher takes no attachments: no menu, only those picked before to take out (#2321).
                    NewAgentAttachmentRows(attachments: attachments, adds: !inlineFirst,
                                           placement: model.link(ref.group)?.uiPlacementProjection(in: ComposerActionPlacement.region.id),
                                           photos: { showPhotos = true },
                                           camera: CameraPicker.isAvailable ? { showCamera = true } : nil,
                                           files: { showFiles = true })
                } header: { Text("First Message") } footer: {
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        if inlineFirst && !attachments.isEmpty {
                            Text(FirstMessage.codexRefusal).accessibilityIdentifier("newChat.codexNote")
                        }
                        if let note = attachments.note {
                            Text(note).accessibilityIdentifier("newChat.attachNote")
                        }
                    }
                }

                Section {
                    TextField(String(localized: "Leave empty to name it from the first message"), text: $tabName)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .submitLabel(.done)
                        .accessibilityIdentifier("newChat.tabName")
                } header: { Text("Tab Name (Optional)") } footer: {
                    Text(String(localized: "workspace.tabNameHelp", defaultValue: "Optional name for the new session tab. If empty, it is named from the first message."))
                }

            }
            .themedPage()
            .navigationTitle("New Chat [Quick Actions ea4b29]")
            .navigationBarTitleDisplayMode(.inline)
            .pageToolbar {
                SheetClose {
                    attachments.cancelUploads()
                    dismiss()
                }
            }
            .safeAreaInset(edge: .bottom) {
                VStack(spacing: Theme.Space.s) {
                // Next to the button, not as the form's last section: below First Message and under this button it went
                // unseen, the button just turned back to Start Chat (and a retry started a second agent).
                let blocker = startBlocker
                if let error {
                    Label(error, systemImage: Theme.Icon.errorFilled)
                        .font(Theme.Font.caption).foregroundStyle(Theme.danger).lineLimit(4)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(Theme.Space.m)
                        .background(.regularMaterial, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
                        .accessibilityIdentifier("newChat.error")
                }
                if let blocker, !(error != nil && blocker.kind == .loadingMachine) {
                    // A grey button alone left the user checking every row for what was missing. On the error's card:
                    // the form scrolls under this inset, and bare text mixed with the form's (#2677, #21356).
                    Label(blocker.message, systemImage: blocker.kind == .presetNeedsModels ? Theme.Icon.ai : Theme.Icon.info)
                        .font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(2)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(Theme.Space.m)
                        .background(.regularMaterial, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
                        .accessibilityIdentifier(blocker.kind == .presetNeedsModels ? "newChat.preset.loading" : "newChat.notReady")
                }
                #if os(iOS) || os(visionOS)
                Button {
                    Task { await start() }
                } label: {
                    HStack(spacing: Theme.Space.s) {
                        if starting { ProgressView().tint(.white) }
                        Text(starting ? startingLabel : String(localized: "Start Chat")).font(Theme.Font.heading)
                            .lineLimit(1).minimumScaleFactor(0.8)
                    }
                    .scaledFrame(maxWidth: .infinity, minHeight: Theme.Size.wellS)
                }
                .themedButton(prominent: true)
                .controlSize(.large)
                .disabled(starting || !ready)
                #endif
                }
                .padding(.horizontal, Theme.Space.xl)
                .padding(.bottom, Theme.Space.s)
            }
            .task(id: [machineID, String(projectApplied), String(machine?.online == true)]) { await loadMachine() }
            .task(id: "\(machineID)|\(desktopStart)|\(codex)") {
                desktopProjects = desktopStart ? DesktopStart.projectsFolder(model.sessionsByMachine[ref] ?? [], codex: codex) ?? "" : ""
            }
            .task(id: machineID) { await workspaceCatalog.refresh([ref.group]) { model.api($0) } }
            .task(id: "\(machineID)|\(workspaceCatalog.revision)") {
                workspaceGroups = WorkspaceStart.groups(WorkspaceStart.choices(workspaceCatalog.workspaces, machine: ref))
            }
            // A provider added from a grayed-out launcher's help (Add Provider): this computer's list again.
            .onChange(of: model.launchersRevision) { _, _ in Task { await loadMachine() } }
            #if DEBUG
            // `-openLauncherPicker YES`: the launcher list open once this computer's launchers are in, for screenshots.
            .navigationDestination(isPresented: $debugLaunchers) { launcherPicker }
            .onChange(of: defaultsFor) { _, now in
                if !now.isEmpty, UserDefaults.standard.bool(forKey: "openLauncherPicker") { debugLaunchers = true }
            }
            #endif
            // The Claude quota under ultracode's row (#1307).
            .task(id: ultracodeShown) { if ultracodeShown { await UsageWindowsStore.shared.loadIfOld(model) } }
            .task(id: "\(modelKey)|\(machine?.online == true)|\(defaultsFor)|\(pickedTier?.name ?? "")") { await loadModels() }
            .task(id: SpacePreset.repositoryLookupKey(machineID: machineID, cwd: cwd, online: machine?.online == true,
                                                      destination: targetPreset)) { await loadRepo() }
            .sheet(isPresented: $typingModel) {
                TypedModelSheet(initial: pickedModel, note: startModelChoice.typedStartNote) { id in
                    clearPickedTier()
                    pickedModel = id
                }
            }
            .onChange(of: effortOptions.map(\.id)) { _, ids in
                // Keep a preset's own effort until its launcher's list arrives; the old list must not clear it.
                guard !presetNeedsModels else { return }
                settleEffort(ids)
            }
            .onChange(of: usesProviderEffort) { _, scoped in
                guard scoped, let tier = pickedTier, !OrchestratorModelLogic.isOrchestratorModelID(tier.model) else { return }
                if providerEffort.isEmpty, let tierEffort = tier.effort, !tierEffort.isEmpty {
                    providerEffort = tierEffort
                    effort = ""
                }
            }
            .onAppear {
                if prompt.isEmpty { prompt = initialPrompt }
                if !forwardedAttached {
                    forwardedAttached = true
                    // no computer picked yet: past the hub's pictures one is turned away with a word, never dropped silently
                    for img in forwardedImages { attachments.add(img, model: model, to: nil) }
                }
                if let preset {
                    machineID = preset.machineID
                    cwd = preset.cwd
                } else if let projectFolder {
                    if !projectApplied {
                        machineID = projectFolder.machine.path
                        cwd = projectFolder.cwd
                        cwdPicked = true
                        projectApplied = true
                    }
                } else {
                    pickDefaultMachine()
                }
            }
            .onChange(of: model.machines) { _, _ in if preset == nil && projectFolder == nil { pickDefaultMachine() } }
            .onChange(of: machine?.home) { _, home in
                guard targetPreset == nil, defaultsFor == machineID, cwd.isEmpty, !cwdPicked,
                      let fallback = NewAgentStart.usableProjectFolder(home)
                else { return }
                cwd = fallback
            }
            // A file is on the computer it was uploaded to (#2321): another one picked takes the files out.
            .onChange(of: machineID) { _, now in
                attachments.computerChanged(to: now) { model.machine(MachineRef(path: $0))?.name }
            }
            .photosPicker(isPresented: $showPhotos, selection: $photoPicks, maxSelectionCount: model.imageLimits(ref.group).perMessage,
                          matching: .images, preferredItemEncoding: .current)
            .onChange(of: photoPicks) { _, items in
                guard !items.isEmpty else { return }
                Task {
                    await attachments.load(items, model: model, to: ref)
                    photoPicks = []
                }
            }
            .fileUploadPicker(isPresented: $showFiles) { urls in attachments.upload(urls, to: ref, model: model) }
            .fullScreenCover(isPresented: $showCamera) {
                CameraPicker { img in attachments.add(img, model: model, to: ref) }.ignoresSafeArea()
            }
            #if DEBUG && (os(iOS) || os(visionOS))
            // `-openNewAgentAttachments photo,build.log`: once this computer's launchers are in, the made-up photo
            // attached and a made-up 3 MB file uploading for every other name, for screenshots and UI tests (#2321).
            .onChange(of: defaultsFor) { _, now in
                guard !now.isEmpty, !debugAttached, let list = UserDefaults.standard.string(forKey: "openNewAgentAttachments") else { return }
                debugAttached = true
                for name in list.split(separator: ",").map(String.init) {
                    if name == "photo" {
                        attachments.add(ChatView.debugPhoto, model: model, to: ref)
                        continue
                    }
                    let url = FileManager.default.temporaryDirectory.appending(path: name)
                    try? Data(count: 3 << 20).write(to: url)
                    attachments.upload([url], to: ref, model: model)
                }
            }
            // `-showNewAgentPrompt YES`: once this computer's launchers are in, First Message scrolled into view and
            // focused, for screenshots of its hint (#4961).
            .onChange(of: defaultsFor) { _, now in
                if !now.isEmpty, UserDefaults.standard.bool(forKey: "showNewAgentPrompt") { promptRequests += 1 }
            }
            #endif
            .interactiveDismissDisabled(starting)
            // A list makes only the rows on screen: First Message is scrolled into view before it can take the focus.
            .onChange(of: promptRequests) { _, _ in
                withAnimation(Theme.Motion.layout) { proxy.scrollTo(Self.promptRow, anchor: .center) }
                Task {
                    try? await Task.sleep(for: .milliseconds(350))
                    promptFocused = true
                }
            }
            }
        }
        .sheet(isPresented: $recoveringAccount) {
            if let agyProfiles, agyProfiles.machine == ref {
                NavigationStack {
                    AgyAccountPicker(profiles: agyProfiles, selected: excludedLauncher,
                                     excluding: excludedLauncher) { choice in
                        pickAccount(choice)
                        recoveringAccount = false
                    }
                    .toolbar { SheetClose { recoveringAccount = false } }
                }
            }
        }
        .sheet(item: $childSource) { source in
            NewWorktreeSheet(group: SpaceGroup(id: source.key, machineID: source.machineID, spaceID: source.sourceID, group: source.group,
                                              name: source.title, index: source.index ?? 0, sessions: []), workspace: source) { made in
                pickedWorkspace = HostWorkspace(machineID: source.machineID, source: source.source, sourceID: made.workspaceID,
                                                title: made.branch, cwd: made.path, parentSourceID: made.parentWorkspaceID, group: source.group)
                cwd = made.path
                cwdPicked = true
                childSource = nil
            }
        }
    }

    private var launcherByHand: Binding<String> {
        Binding(get: { launcher }, set: { next in
            clearPickedTier()
            if launcher != next { orchestrator = nil }
            chosenAccount = nil
            launcher = next
        })
    }

    private func pickAccount(_ choice: AgyAccountChoice) {
        guard choice.selected(on: ref, in: launchers) != nil, let agyProfiles, agyProfiles.machine == ref,
              agyProfiles.accounts.canSelect(choice.launcher, excluding: excludedLauncher) else { return }
        launcherByHand.wrappedValue = choice.launcher
        chosenAccount = choice
    }

    private var modelByHand: Binding<String> {
        Binding(get: { pickedModel }, set: { next in
            clearPickedTier()
            pickedModel = next
            if OrchestratorModelLogic.isOrchestratorModelID(next) {
                effort = ""
                providerEffort = ""
            } else if !next.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                orchestrator = nil
            } else if !isOrchestratorActive {
                orchestrator = nil
            }
        })
    }

    private var effortByHand: Binding<String> {
        Binding(get: { usesProviderEffort ? providerEffort : effort }, set: { value in
            clearPickedTier()
            if usesProviderEffort { providerEffort = value } else { effort = value }
        })
    }

    /// Only a manual edit unmarks a preset; filling its fields and settling its model list do not.
    private func clearPickedTier() {
        pickedTier = nil
        presetLoading = false
    }

    /// Fills exactly the three ordinary start fields. `restoredModel` carries the model onto a new launcher's list.
    private func pickTier(_ tier: AgentPreset) {
        pickedTier = tier
        if launcher != tier.launcher { chosenAccount = nil }
        launcher = tier.launcher
        let isOrch = OrchestratorModelLogic.isOrchestratorModelID(tier.model)
        let limited = StartModes.limited(launchers.first { $0.name == tier.launcher })
        effort = isOrch || limited ? "" : tier.effort ?? ""
        providerEffort = isOrch ? "" : (limited ? tier.effort ?? "" : "")
        orchestrator = isOrch ? tier.orchestrator?.normalized() : nil
        restore(model: tier.model ?? "")
        let expected = modelList.catalogKey(ref, launcher: tier.launcher, host: modelHost)
        presetLoading = presetNeedsList(tier) && (modelList.key != expected || modelsLoading)
    }

    private var launcherPicker: some View {
        LauncherPicker(launchers: launchers, selection: launcherByHand, allowDefault: unifiedModels, defaultLabel: defaultLabel,
                       defaultBlock: unifiedModels ? launchers.first(where: { $0.name == defaultLauncher })?.block : nil,
                       // The provider wizard saves to the hub-level group: on another group's computer it would land elsewhere.
                       addsProvider: ref.group == (model.hub?.group ?? ""),
                       unavailable: model.launcherUnavailable[ref] ?? [], profiles: agyProfiles,
                       excludedLauncher: excludedLauncher, needsAccount: needsAccount, pickAccount: pickAccount)
            .id(ref)
    }

    /// The machines offered: the current assistant's (`AppModel.scopedMachines`), and of them this hub's when a todo is
    /// handed over (`onlyGroup`).
    private var machinesShown: [Machine] {
        #if os(iOS)
        if let inboxMachine { return Self.offered(model.machines.filter { inboxMachine($0) }, onlyGroup: onlyGroup) }
        #endif
        return Self.offered(model.scopedMachines(), onlyGroup: onlyGroup)
    }

    /// Not one waiting to be confirmed (the hub refuses it, 409 machine_pending): it is not the user's yet.
    static func offered(_ machines: [Machine], onlyGroup: String?) -> [Machine] {
        machines.filter { m in !m.isPending && (onlyGroup.map { m.group == $0 } ?? true) }
    }

    /// The remembered machine belongs to another hub than the one the todo is on.
    private var machineOutsideGroup: Bool { onlyGroup.map { machine?.group != $0 } ?? false }

    /// The remembered machine is another assistant's than the one whose computers are offered.
    private var machineOutsideScope: Bool {
        #if os(iOS)
        if inboxMachine != nil { return machine == nil }
        #endif
        return machine.map { !model.assistantScope.has($0.manager, group: $0.group) } ?? false
    }

    /// The setups that started an Agent here before (#2134), one store for the app.
    private var recents: RecentSetupsStore { .shared }

    /// The Recent section: setups on the machines offered here (this hub's for a todo), at most three.
    private var recentCards: [(card: RecentSetupCard, machine: Machine)] {
        let shown = machinesShown
        return recents.cards(shown.map { .init(id: $0.ref.path, online: $0.online) }).compactMap { c in
            shown.first { $0.ref.path == c.setup.machine }.map { (RecentSetupCard(setup: c.setup, online: c.online), $0) }
        }
    }

    /// A card's setup in every field and the first message focused; it never starts (Start stays the user's).
    private func pickRecent(_ card: RecentSetupCard) {
        guard let fill = card.fill, model.machine(MachineRef(path: fill.machine))?.online == true else { return }
        Haptics.tap()
        pickedRecent = card.setup
        if fill.machine == machineID, defaultsFor == machineID {
            apply(fill)
        } else {
            // Another machine (or this one still loading): filled in once its launchers and directories are in.
            pendingFill = fill
            machineID = fill.machine
        }
        promptRequests += 1
    }

    /// A card's choices, on its machine with its launchers in: a launcher it no longer has is replaced as a saved one
    /// would be, and the model goes only with the launcher it was picked for.
    private func apply(_ fill: RecentSetupCard.Fill) {
        pendingFill = nil
        clearPickedTier()
        orchestrator = nil
        pickedWorkspace = nil
        cwd = fill.cwd
        cwdPicked = !fill.cwd.isEmpty
        if launcher != fill.launcher { chosenAccount = nil }
        launcher = fill.launcher
        if let m = fill.mode { mode = m }
        if let e = fill.effort { effort = e }
        if !launchers.contains(where: { $0.name == launcher }), !(unifiedModels && launcher.isEmpty) {
            launcher = unifiedModels ? "" : LauncherChoices.initial(saved: nil, in: launchers)
        }
        restore(model: launcher == fill.launcher ? fill.model : "")
    }

    /// Picks a model for the launcher that will run: now when its list is the one on screen, else once `loadModels`
    /// moves to it (moving to another launcher's list starts over from the default).
    private func restore(model id: String) {
        let key = modelKey
        if modelList.key == key {
            pickedModel = id
            restoredModel = nil
        } else {
            restoredModel = RestoredModel(key: key, id: id)
        }
    }

    /// The card tapped last, while every field still holds what it filled in.
    private func showsPicked(_ s: RecentSetup) -> Bool {
        guard pickedRecent == s, pendingFill == nil, machineID == s.machine, cwd == s.cwd, launcher == s.launcher,
              (restoredModel?.id ?? pickedModel) == s.model else { return false }
        return s.agentType != "claude" || (mode == s.mode && effort == s.effort)
    }

    /// The setup a start records (#2134): the fields as they are, the model the start sends ("" for the default).
    private func recentSetup(agent: String) -> RecentSetup {
        let claude = agent == "claude"
        return RecentSetup(machine: machineID, cwd: desktopScratch ? "" : cwd, launcher: launcher, model: sentModel ?? "", agentType: agent,
                           mode: claude ? mode : "", effort: claude ? effort : "", at: "")
    }

    private func record(_ setup: RecentSetup) {
        var s = setup
        s.at = RecentSetups.at(.now)
        recents.record(s)
    }

    /// Remember the last machine, but fall back to the first online one (machines may arrive after the sheet opens).
    private func pickDefaultMachine() {
        if machine == nil || machine?.online == false || machine?.isPending == true || machineOutsideGroup || machineOutsideScope,
           let m = machinesShown.first(where: \.online) ?? machinesShown.first {
            machineID = m.ref.path
        }
    }

    private func machineCard(_ m: Machine) -> some View {
        let selected = m.ref.path == machineID
        return Button {
            Haptics.tap()
            pendingFill = nil
            machineID = m.ref.path
        } label: {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                HStack {
                    ThemedIcon(m.symbol).font(Theme.Font.title)
                    Spacer()
                    Circle().fill(m.online ? Theme.positive : Color.secondary.opacity(0.4)).scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
                }
                Text(m.name).font(Theme.Font.secondaryStrong).lineLimit(1)
                // Several groups of hubs: which group the machine is in, where the host name was.
                Text(m.online ? (m.groupLabel ?? m.hostname ?? String(localized: "Online")) : String(localized: "Offline [Machine Entity be1b4f]")).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
            }
            .scaledFrame(width: Theme.Size.box120, alignment: .leading)
            .padding(Theme.Space.m)
            .background(selected ? Theme.accent.opacity(0.14) : Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous).stroke(selected ? Theme.accent : .clear, lineWidth: 1.5))
            .opacity(m.online ? 1 : 0.55)
        }
        .buttonStyle(.plain)
        .disabled(!m.online)
        .accessibilityIdentifier("newChat.machine.\(m.ref.path)")
    }

    /// The model purpose a new Agent inherits.
    /// Nil when the hub is older and has no model configuration (404);
    /// every other error propagates to the caller.
    private func purposeForNewChat(_ api: APIClient) async throws -> ModelPurpose? {
        do {
            return try await api.modelPurpose("agent.new").purpose
        } catch let e as APIError where e.status == 404 {
            return nil
        }
    }

    private func loadMachine() async {
        let id = machineID
        if projectFolder != nil && !projectApplied { return }
        // Another machine: the last one's directories and launchers go now, not when this one's hub answers. Until then
        // they were offered under this machine's card, and stayed there when its hub could not be reached.
        if shownFor != id {
            if !shownFor.isEmpty { forgetLastMachine() }
            shownFor = id
            agyProfiles = AgyProfilesModel(machine: ref)
        }
        guard !id.isEmpty, machine?.online == true else { loading = false; return }
        guard let api = model.api(ref.group) else {
            loading = false
            error = String(localized: "Can't reach this computer's hub. Try again later.")
            return
        }
        let group = ref.group
        // Still the load the sheet is waiting for: not one for a machine picked before (its task is cancelled, but an
        // answer can be in already), nor one cut short by a pushed page (it runs again when the page pops).
        func current() -> Bool { !Task.isCancelled && machineID == id }
        loading = true
        defer { if current() { loading = false } }
        error = nil
        do {
            // The three requests are independent; start all of them together,
            // then apply the purpose result before launchers and dirs finish.
            async let p: ModelPurpose? = purposeForNewChat(api)
            // Read again each time, not the app's cached list: a launcher's health here (#1643) changes behind it (a
            // start that fails blocks it, one that works clears it), and the web's dialog reads it fresh too.
            async let l = model.launchersForStart(ref)
            async let d = api.dirs(machine: ref.id, path: "")
            let purpose = try await p
            guard current() else { return }
            purposeGroup = group
            if let purpose {
                defaultLauncher = purpose.effective.provider.map { provider in
                    provider.hasPrefix("launcher.")
                        ? String(provider.dropFirst("launcher.".count)) : provider
                } ?? ""
                configuredModel = purpose.effective.model ?? ""
                configuredOrchestrator = purpose.effective.orchestrator?.normalized()
                unifiedModels = true
            } else {
                // 404: an older hub without model configuration.
                unifiedModels = false
            }
            let (ls, dirs) = try await (l, d)
            guard current() else { return }
            launchers = ls
            agyProfiles?.setLaunchers(ls)
            tiers = model.launcherTiers[ref] ?? []
            profile = model.launcherTierProfile[ref]
            recent = dirs.recent ?? []
            let firstLoad = defaultsFor != machineID
            if firstLoad {
                let folderKey = "cwd.\(id)"
                let savedFolder = UserDefaults.standard.string(forKey: folderKey)
                let sessions = model.sessionsByMachine[ref] ?? []
                var unavailable = Set<String>()
                var historyUnavailable = false
                if targetPreset == nil, !cwdPicked, pendingFill == nil {
                    // The node has already checked the recent directories. A
                    // saved choice and session history have no such guarantee.
                    let remembered = NewAgentStart.usableProjectFolder(savedFolder)
                    let history = NewAgentStart.recentDirFolder(recent) == nil
                        ? NewAgentStart.recentSessionFolder(sessions, machine: ref) : nil
                    let candidates = Set([remembered, history].compactMap { $0 }).subtracting(recent.map(\.path))
                    unavailable = await api.unavailableStartFolders(machine: ref.id, paths: Array(candidates))
                    guard current(), defaultsFor != id else { return }
                    if let history { historyUnavailable = unavailable.contains(history) }
                    if let savedFolder, let remembered, unavailable.contains(remembered),
                       UserDefaults.standard.string(forKey: folderKey) == savedFolder {
                        UserDefaults.standard.removeObject(forKey: folderKey)
                    }
                }
                defaultsFor = machineID
                let saved = UserDefaults.standard.string(forKey: "launcher.\(machineID)")
                mode = UserDefaults.standard.string(forKey: "mode.\(machineID)") ?? ""
                effort = UserDefaults.standard.string(forKey: "effort.\(machineID)") ?? ""
                if unifiedModels { launcher = ""; effort = ""; orchestrator = nil }
                else { launcher = LauncherChoices.initial(saved: saved, in: ls) }
                if let preset = targetPreset {
                    cwd = preset.cwd
                } else if !cwdPicked {
                    cwd = NewAgentStart.defaultFolder(
                        saved: savedFolder.flatMap { unavailable.contains($0.trimmingCharacters(in: .whitespacesAndNewlines)) ? nil : $0 },
                        recent: recent,
                        sessions: historyUnavailable ? [] : sessions,
                        machine: ref,
                        machineHome: machine?.home,
                        dirsPath: dirs.path
                    )
                }
            }
            if !ls.contains(where: { $0.name == launcher }), !(unifiedModels && launcher.isEmpty) {
                chosenAccount = nil
                launcher = unifiedModels ? "" : LauncherChoices.initial(saved: nil, in: ls)
            }
            // A card tapped for this machine wins over its saved defaults (#2134); without one, the model is the one its
            // latest recent setup with this launcher started (none: the default).
            if let fill = pendingFill, fill.machine == machineID {
                apply(fill)
            } else if firstLoad, runEntry?.startsOmp != true {
                restore(model: recents.model(machine: machineID, launcher: launcher))
            }
            if firstLoad, excludedLauncher != nil { recoveringAccount = true }
        } catch {
            guard current(), !error.isCancellation else { return }
            // No answer at all (out of reach, timed out): said, not left as an empty sheet with a grey button.
            self.error = error.shown ?? String(localized: "Can't reach this computer's hub. Try again later.")
        }
    }

    /// What belonged to the machine picked before: its directories, launchers, the picks made from them and their
    /// saved defaults (applied again for the next machine), and its hub's New Agent model when the new machine is in
    /// another group of hubs.
    private func forgetLastMachine() {
        changedComputer = true
        chosenAccount = nil
        recoveringAccount = false
        pickedWorkspace = nil
        recent = []
        launchers = []
        tiers = []
        profile = nil
        pickedTier = nil
        presetLoading = false
        launcher = ""
        mode = ""
        providerMode = ""
        providerEffort = ""
        effort = ""
        orchestrator = nil
        restoredModel = nil
        defaultsFor = ""
        loading = false
        error = nil
        if preset == nil { cwd = "" }
        cwdPicked = false
        if purposeGroup != ref.group {
            unifiedModels = false
            defaultLauncher = ""
            configuredModel = ""
            configuredOrchestrator = nil
            purposeGroup = nil
        }
    }

    /// New Agent's Model row: loading, the pick (into the list), why it cannot be picked, or what went wrong (and then
    /// "Enter Model ID…" where one can be typed anyway).
    @ViewBuilder private var modelRow: some View {
        if let modelsError {
            HStack(spacing: Theme.Space.m) {
                ThemedIcon(Theme.Icon.error).foregroundStyle(Theme.cautionText)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text("Couldn't Load Models").font(Theme.Font.heading).lineLimit(1)
                    Text(modelsError).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(3)
                }
                Spacer(minLength: Theme.Space.s)
                Button { Task { await loadModels(refresh: true) } } label: { ThemedIcon(Theme.Icon.retry) }
                    .buttonStyle(.borderless)
                    .accessibilityLabel("Retry [Components b8784c]")
            }
            .accessibilityIdentifier("newChat.model.error")
            if typesWithoutList {
                HStack(spacing: Theme.Space.m) {
                    Button { typingModel = true } label: {
                        modelLabel(title: pickedModel.isEmpty ? String(localized: "Enter Model ID…") : SessionModes.gptModelName(pickedModel) ?? pickedModel,
                                   detail: pickedModel.isEmpty ? String(localized: "Without the list, a model can still be used by its ID") : String(localized: "Typed model ID"),
                                   trailing: pickedModel.isEmpty ? Theme.Icon.keyboard : nil)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("newChat.model.enter")
                    // A typed pick can be dropped again: the start goes with the launcher's default.
                    if !pickedModel.isEmpty {
                        Button { clearPickedTier(); pickedModel = "" } label: { ThemedIcon(Theme.Icon.clear).foregroundStyle(.secondary) }
                            .buttonStyle(.borderless)
                            .accessibilityLabel("Use Default Model")
                            .accessibilityIdentifier("newChat.model.clearTyped")
                    }
                }
            }
        } else if let c = modelChoice, c.canPick {
            NavigationLink {
                LauncherModelPicker(choice: c, picked: modelByHand, refresh: { await loadModels(refresh: true) }, owner: runLauncher, offersTyping: true,
                                    agyProfiles: agyProfiles,
                                    forget: { id in await modelList.forget(id, machine: ref, launcher: runLauncher, host: modelHost) },
                                    forgetError: modelList.forgetError,
                                    defaultFooter: c.configured.isEmpty ? String(localized: "No model chosen: runs with the launcher's own settings.")
                                        : String(localized: "No model chosen: runs with the launcher's own settings and Model Configuration."))
            } label: {
                modelLabel(title: c.selected?.displayName ?? c.typed.map { SessionModes.gptModelName($0) ?? $0 } ?? String(localized: "Default Model"),
                           detail: c.detail, trailing: nil)
            }
            .accessibilityIdentifier("newChat.model")
        } else if let c = modelChoice, c.showsLocked, let locked = c.list.locked {
            modelLabel(title: String(localized: "Default Model"), detail: locked, trailing: Theme.Icon.locked)
                .accessibilityElement(children: .combine) // one row, read with why, like the pickable one
                .accessibilityIdentifier("newChat.model.locked")
        } else if modelsLoading {
            modelLabel(title: String(localized: "Model [Assistant View c98e11]"), detail: String(localized: "Loading models for \(runEntry?.title ?? runLauncher)…"), trailing: nil)
                .accessibilityIdentifier("newChat.model.loading")
        }
    }

    private func modelLabel(title: String, detail: String?, trailing: String?) -> some View {
        HStack {
            ThemedIcon(Theme.Icon.ai).foregroundStyle(Theme.accent)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(title).font(Theme.Font.heading).lineLimit(1)
                if let detail {
                    Text(detail).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(2).truncationMode(.middle)
                }
            }
            Spacer()
            if modelsLoading { ProgressView().controlSize(.small) }
            if let trailing { ThemedIcon(trailing).foregroundStyle(.secondary) }
        }
    }

    /// Drops an effort only after the list for the launcher and model that will run has settled.
    private func settleEffort(_ ids: [String]) {
        // Only the picker on screen: the remembered Claude Code effort is not dropped for a provider-scoped launcher's
        // model, whose own pick is `providerEffort`.
        if usesProviderEffort {
            if !providerEffort.isEmpty, !ids.contains(providerEffort) { providerEffort = "" }
        } else if !effort.isEmpty, !ids.contains(effort) { effort = "" }
    }

    /// The model list of the launcher that will run. Again only when that launcher (or machine) changed, or refresh:
    /// `.task` runs again when a pushed list pops. A typed pick stays when the list comes (it isn't in it, #1644); another
    /// launcher or machine starts over from the default. A preset picked during a request schedules its own completion,
    /// so an older request cannot clear its loading state or validate against the previous launcher's list.
    private func loadModels(refresh: Bool = false) async {
        let key = modelKey
        let needsPresetList = presetNeedsList(pickedTier)
        if needsPresetList { presetLoading = modelList.key != key || modelList.loading }
        if !refresh, modelList.key == key, modelList.list != nil || modelList.loading {
            if !needsPresetList { return }
            if !modelList.loading {
                presetLoading = false
                settleEffort(effortOptions.map(\.id))
                return
            }
        }
        if modelList.key != key {
            pickedModel = ""
            if restoredModel == nil && pickedTier == nil { orchestrator = nil }
        }
        // A recent setup's or preset's model, or the machine's (#2134): picked before the list comes, so its efforts show.
        if let r = restoredModel, r.key == key {
            pickedModel = r.id
            restoredModel = nil
        }
        modelList.select(ref, launcher: runLauncher, host: modelHost)
        // Only once this machine's launchers are in: before that `launcher` is still the last machine's.
        guard defaultsFor == machineID, launchers.contains(where: { $0.name == runLauncher }), machine?.online == true else { return }
        restoredModel = nil // one left was for a launcher no longer picked
        let requestedTier = pickedTier
        await modelList.load(ref, launcher: runLauncher, refresh: refresh, host: modelHost)
        if modelKey == key, pickedTier == requestedTier {
            presetLoading = false
            settleEffort(effortOptions.map(\.id))
        }
    }

    /// What names the worktree's branch: the todo's name, else the first message, else the folder.
    private var worktreeNameHint: String {
        AgentWorktree.nameHint(prompt: nameHint ?? prompt, cwd: cwd)
    }

    /// Asks the computer whether the folder is in a Git repository, a moment after it stops changing.
    private func loadRepo() async {
        repo = nil
        let dir = cwd
        guard targetPreset == nil, !dir.isEmpty, machine?.online == true, let api = model.api(ref.group) else { return }
        try? await Task.sleep(for: .milliseconds(400))
        guard !Task.isCancelled else { return }
        let st = await api.worktreeStatus(machine: ref.id, cwd: dir)
        guard !Task.isCancelled, targetPreset == nil, dir == cwd else { return }
        repo = st
    }

    private func start() async {
        #if os(iOS)
        if inboxMachine != nil, machine == nil {
            error = InboxHandOffRoute.unavailable.message
            return
        }
        #endif
        guard ready, defaultsFor == machineID else { return }
        guard let api = model.api(ref.group) else {
            error = String(localized: "Can't reach this computer's hub. Try again later.")
            return
        }
        starting = true
        error = nil
        defer { starting = false }
        let startMachine = machineID
        let setup = recentSetup(agent: codex ? "codex" : startAgent)
        // In a worktree of its own (#6115): made first; a failure says why, and nothing starts.
        var dir = desktopScratch ? "" : cwd // the desktop app's scratch folder, which the computer picks (#5480)
        if inWorktree, !desktopScratch, targetPreset == nil, repo?.path.isEmpty == false {
            do {
                dir = try await api.addAgentWorktree(machine: ref.id, cwd: cwd, nameHint: worktreeNameHint, branch: worktreeBranch).path
            } catch {
                self.error = String(localized: "Couldn't create the worktree: \(error.shown ?? error.localizedDescription) [Agent Worktree]")
                Haptics.error()
                return
            }
        }
        guard machineID == setup.machine, !needsAccount else { return }
        do {
            let p = prompt.trimmingCharacters(in: .whitespacesAndNewlines)
            let name = tabName.trimmingCharacters(in: .whitespacesAndNewlines)
            // The first message: a todo's context block (when a todo is handed over), then what was typed.
            let outgoing = contextBlock.map { p.isEmpty ? $0 : "\($0)\n\n\(p)" } ?? p
            if StartModes.terminalTraex(runEntry) {
                let first = FirstMessage.text(prompt: prompt, contextBlock: contextBlock, paths: attachments.paths,
                                              photos: attachments.images.count)
                if !first.isEmpty && attachments.isEmpty {
                    // A terminal Traex makes its own session from the inline prompt, as Android and the web start it.
                    // Do not reuse Claude's pre-assigned id or send the text again as an ordinary message (#1842).
                    let s = try await api.start(.init(machineID: ref.id, cwd: dir, launcher: runLauncher, agentType: "traex", prompt: first,
                                                      workspaceID: targetPreset?.workspaceID, host: targetPreset?.host,
                                                      model: sentModel, tabName: name.isEmpty ? nil : name,
                                                      nameHint: nameHint ?? (p.isEmpty ? nil : p), todoID: todoID))
                    UserDefaults.standard.set(launcher, forKey: "launcher.\(machineID)")
                    UserDefaults.standard.set(cwd, forKey: "cwd.\(machineID)")
                    record(setup)
                    Haptics.success()
                    model.adopt(s)
                    onStarted(s)
                    return
                }
            }
            if inlineFirst {
                // Codex picks its thread's id once it has the first message: it goes with the start, which answers
                // with that thread (one session, already working on it). With none, the start answers with Codex
                // waiting for it (Session.awaitingFirstMessage). omp gets it in its command, and the start answers with
                // its session once the node has it (docs/integrations/omp.md).
                // A Codex of Paseo's that lists its modes (#8261) takes the mode and effort picked for it; any other keeps
                // its own, and omp takes none (`StartModes`).
                let s = try await api.start(.init(machineID: ref.id, cwd: dir, launcher: launcher, prompt: contextBlock == nil ? prompt : outgoing,
                                                  workspaceID: targetPreset?.workspaceID, host: targetPreset?.host,
                                                  permissionMode: listsModes ? StartModes.sent(providerMode, for: runEntry) : nil,
                                                  effort: listsModes && !isOrchestratorActive ? providerEffortSent : nil,
                                                  model: sentModel, tabName: name.isEmpty ? nil : name,
                                                  nameHint: nameHint ?? (p.isEmpty ? nil : p), todoID: todoID,
                                                  orchestrator: sentOrchestrator))
                UserDefaults.standard.set(launcher, forKey: "launcher.\(machineID)")
                UserDefaults.standard.set(cwd, forKey: "cwd.\(machineID)")
                record(setup)
                Haptics.success()
                model.adopt(s)
                onStarted(s)
                return
            }
            // The hub answers at once and starts claude in the background; the first message goes out as an ordinary
            // message (on screen right away, typed in once claude is ready).
            // Only a mode the launcher runs (`StartModes.sent`): a Plan Only remembered from a Claude Code start never
            // reaches a Paseo provider of another kind, which refuses it (#8144).
            let s = try await api.start(.init(machineID: ref.id, cwd: dir, launcher: launcher, prompt: nil,
                                              workspaceID: targetPreset?.workspaceID, host: targetPreset?.host,
                                              permissionMode: StartModes.sent(startMode, for: runEntry),
                                              effort: isOrchestratorActive ? nil : (usesProviderEffort ? providerEffortSent : (effort.isEmpty ? nil : effort)),
                                              model: sentModel, tabName: name.isEmpty ? nil : name,
                                              async: true, nameHint: nameHint ?? (p.isEmpty ? nil : p), todoID: todoID,
                                              ultracode: sendsUltracode ? true : nil,
                                              orchestrator: sentOrchestrator))
            if !unifiedModels {
                UserDefaults.standard.set(launcher, forKey: "launcher.\(machineID)")
                // The remembered effort is Claude Code's: a provider-scoped launcher's start leaves it as it was (#8261).
                if !usesProviderEffort { UserDefaults.standard.set(effort, forKey: "effort.\(machineID)") }
            }
            // The remembered mode is Claude Code's: a limited launcher's start leaves it as it was.
            if !limitedModes { UserDefaults.standard.set(mode, forKey: "mode.\(machineID)") }
            UserDefaults.standard.set(cwd, forKey: "cwd.\(machineID)")
            record(setup)
            Haptics.success()
            model.adopt(s)
            // The photos and the uploaded files' paths go with it (#2321).
            let photos = attachments.images.map(\.1)
            let first = FirstMessage.text(prompt: prompt, contextBlock: contextBlock, paths: attachments.paths, photos: photos.count)
            if let onFirstMessage {
                // Preserve sendNow's immediate local bubble and background send. Only its new pending message is handed
                // to the inbox's delivery observer; onStarted below still runs without waiting for the hub's answer.
                let existing = Set(model.chat(s.key).pending.map(\.id))
                var message: PendingMessage?
                if !first.isEmpty, model.sendNow(s.key, text: first, images: photos) {
                    message = model.chat(s.key).pending.last { !existing.contains($0.id) }
                }
                onFirstMessage(s, message)
            } else if !first.isEmpty {
                model.sendNow(s.key, text: first, images: photos)
            }
            onStarted(s)
        } catch {
            // A folder can disappear after the sheet opens. Keep the draft
            // and require a new choice instead of resubmitting the same path.
            if (error as? APIError)?.code == "directory_missing", preset == nil,
               machineID == startMachine, cwd == dir, !dir.isEmpty {
                let key = "cwd.\(startMachine)"
                if UserDefaults.standard.string(forKey: key) == dir {
                    UserDefaults.standard.removeObject(forKey: key)
                }
                pickedWorkspace = nil
                pickedRecent = nil
                recent.removeAll { $0.path == dir }
                cwd = ""
                cwdPicked = true
                inWorktree = false
            }
            if sendsUltracode, Ultracode.refused(error) {
                // The hub won't start it with ultracode here (an old node, a CLI or engine that can't take it): asking
                // again would get the same answer, so the switch goes off and Start Chat starts it without.
                ultracode = false
                self.error = String(localized: "Couldn't start with ultracode: \(Ultracode.errorText(error)). Retry starts without it")
            } else {
                self.error = error.shown
            }
            Haptics.error()
        }
    }

    /// The start asks for ultracode: offered, not blocked, switched on.
    private var sendsUltracode: Bool { ultracodeShown && ultracodeBlocked == nil && ultracode }

    /// A model to pick for one launcher's list ("path|launcher", `LauncherModelsModel.key`).
    private struct RestoredModel: Equatable {
        var key: String
        var id: String
    }
}

/// The active model profile's Agent presets. A blocked launcher's health reason stays on its disabled row; picking any
/// other row only fills New Agent's ordinary launcher, model and effort fields.
struct AgentPresetPicker: View {
    var tiers: [AgentPreset]
    var profile: AgentPresetProfile?
    var launchers: [Launcher]
    var picked: AgentPreset?
    var onPick: (AgentPreset) -> Void
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        List {
            Section {
                ForEach(tiers) { tier in row(tier) }
            } header: {
                if let profile { Text(profile.name) }
            } footer: {
                Text("Picking a preset fills the launcher, model and thinking effort for this start.")
            }
        }
        .themedPage()
        .navigationTitle("Preset")
        #if os(iOS) || os(visionOS)
        .navigationBarTitleDisplayMode(.inline)
        #endif
    }

    private func row(_ tier: AgentPreset) -> some View {
        let block = launchers.first { $0.name == tier.launcher }?.block
        let selected = picked?.name == tier.name
        return Button {
            onPick(tier)
            Haptics.tap()
            dismiss()
        } label: {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Text(String(localized: "Preset \(tier.name)"))
                        .font(Theme.Font.heading).foregroundStyle(Color.primary)
                    if let description = tier.description, !description.isEmpty {
                        Text(description).font(Theme.Font.secondary).foregroundStyle(Color.secondary).fixedSize(horizontal: false, vertical: true)
                    }
                    Text(runs(tier)).font(Theme.Font.label).foregroundStyle(Color.secondary).fixedSize(horizontal: false, vertical: true)
                    if let block { LauncherBlockLine(block: block) }
                }
                Spacer(minLength: Theme.Space.s)
                if selected { ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent).fontWeight(.semibold) }
            }
            .contentShape(.rect)
        }
        .disabled(block != nil)
        .accessibilityIdentifier("newChat.preset.\(tier.name)")
        .accessibilityAddTraits(selected ? .isSelected : [])
    }

    private func runs(_ tier: AgentPreset) -> String {
        let isOrch = OrchestratorModelLogic.isOrchestratorModelID(tier.model)
        let effort = isOrch ? nil : tier.effort.flatMap { $0.isEmpty ? nil : SessionModes.effortLabel($0) ?? $0 }
        let orch = isOrch ? OrchestratorModelLogic.formatSummary(tier.orchestrator) : nil
        return [tier.launcher, tier.model, effort, orch].compactMap { $0?.isEmpty == false ? $0 : nil }.joined(separator: " · ")
    }
}

/// New Agent's launchers. One grayed out on this computer (`Launcher.block`, #1643) stays listed with why; choosing it
/// shows how to fix it instead of picking it, and the help's Try Anyway picks it after all. A provider the hub leaves out
/// here (`unavailable`, #8109) comes after them, off with why.
struct LauncherPicker: View {
    @Environment(AppModel.self) private var app
    var launchers: [Launcher]
    @Binding var selection: String
    var allowDefault = false
    /// The first row's words: 「默认：…」 (what runs with no pick).
    var defaultLabel = String(localized: "Use Model Configuration")
    /// Why the launcher Default runs is grayed out on this computer; nil when it is not. Default stays pickable: it is
    /// Model Settings' choice, said under it.
    var defaultBlock: LauncherBlock? = nil
    /// The help offers Add Provider: the computer is in the hub group the provider wizard saves to. So does How to Fix of
    /// a provider left out here: Settings' provider pages read that group's hub.
    var addsProvider = true
    /// The Persona-managed providers the hub leaves out on this computer, with why (#8109: their own-service rule).
    var unavailable: [UnavailableLauncher] = []
    let profiles: AgyProfilesModel?
    let excludedLauncher: String?
    let needsAccount: Bool
    let pickAccount: (AgyAccountChoice) -> Void
    @State private var choosingAccount = false
    @State private var pendingAccount: AgyAccountChoice?
    @Environment(\.dismiss) private var dismiss
    @State private var query = ""
    /// The grayed-out launcher whose help is open.
    @State private var help: Launcher?
    /// Try Anyway in the help: picked once the help has closed, then the list closes too.
    @State private var pickAfterHelp: String?

    var body: some View {
        List {
            if allowDefault {
                Button {
                    selection = ""
                    dismiss()
                } label: {
                    HStack {
                        if let defaultBlock {
                            // Why under the words, in the Label's title column: lined up with the title and the separator.
                            Label {
                                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                    Text(defaultLabel).lineLimit(1)
                                    LauncherBlockLine(block: defaultBlock)
                                }
                            } icon: {
                                ThemedIcon(Theme.Icon.model)
                            }
                        } else {
                            Label(defaultLabel, systemImage: Theme.Icon.model).lineLimit(1)
                        }
                        Spacer()
                        if selection.isEmpty { ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent).fontWeight(.semibold) }
                    }
                }
                .accessibilityIdentifier("launcherPicker.default")
            }
            ForEach(AgyAccountChoice.products(LauncherChoices.shown(launchers, query: query))) { l in
                if AgyAccountChoice.matches(l.name), let profiles {
                    Button { choosingAccount = true } label: {
                        AgyProductRow(profiles: profiles, selected: needsAccount ? nil : selection)
                    }
                    .accessibilityIdentifier("launcherPicker.agy")
                } else if let block = l.block {
                    blockedRow(l, block)
                } else {
                    Button {
                        selection = l.name
                        Haptics.tap()
                        dismiss()
                    } label: {
                        HStack {
                            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                Text(l.title).font(Theme.Font.heading.monospaced()).foregroundStyle(Color.primary)
                                chips(l, look: .neutral)
                            }
                            Spacer()
                            if l.name == selection { ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent).fontWeight(.semibold) }
                        }
                    }
                }
            }
            // Not just missing (#8109): a provider left out here is said after the launchers, in the main chat sheet's row,
            // and never picked. How to Fix opens its page in Settings › Model providers, whose Computers has the switch.
            let skipped = UnavailableLauncher.shown(unavailable, after: launchers, query: query)
            if !skipped.isEmpty {
                Section(String(localized: "Unavailable here")) {
                    ForEach(skipped) { u in
                        if addsProvider {
                            NavigationLink { ModelLauncherDetailView(name: u.name) } label: { UnavailableLauncherRow(item: u, fixable: true) }
                                .accessibilityHint(Text("Shows how to fix it"))
                                .accessibilityIdentifier("launcherPicker.unavailable.\(u.name)")
                        } else {
                            UnavailableLauncherRow(item: u)
                                .accessibilityElement(children: .combine)
                                .accessibilityIdentifier("launcherPicker.unavailable.\(u.name)")
                        }
                    }
                }
            }
        }
        .pageSearchable(text: $query, prompt: String(localized: "Function name or model"))
        .themedPage()
        .navigationTitle("Launcher")
        .task(id: profiles?.machine) {
            if launchers.contains(where: { AgyAccountChoice.matches($0.name) }) { await profiles?.load(app) }
        }
        .sheet(isPresented: $choosingAccount, onDismiss: {
            guard let choice = pendingAccount else { return }
            pendingAccount = nil
            pickAccount(choice)
            dismiss()
        }) {
            if let profiles {
                NavigationStack {
                    AgyAccountPicker(profiles: profiles, selected: needsAccount ? nil : selection,
                                     excluding: excludedLauncher) { choice in
                        pendingAccount = choice
                        choosingAccount = false
                    }
                    .toolbar { SheetClose { choosingAccount = false } }
                }
            }
        }
        .sheet(item: $help, onDismiss: {
            guard let name = pickAfterHelp else { return }
            pickAfterHelp = nil
            selection = name
            Haptics.tap()
            dismiss()
        }) { l in
            LauncherBlockedHelp(launcher: l, block: l.block ?? LauncherBlock(kind: ""), addsProvider: addsProvider) {
                pickAfterHelp = l.name
                help = nil
            }
        }
        #if DEBUG
        .task { // `-showLauncherHelp <name>`: that launcher's help open, for screenshots
            if let name = UserDefaults.standard.string(forKey: "showLauncherHelp"), let l = launchers.first(where: { $0.name == name && $0.block != nil }) {
                try? await Task.sleep(for: .seconds(1))
                help = l
            }
        }
        #endif
    }

    /// Grayed out: the name dimmed, why under it, and a tap opens how to fix it.
    private func blockedRow(_ l: Launcher, _ block: LauncherBlock) -> some View {
        Button {
            help = l
            Haptics.tap()
        } label: {
            HStack {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    // Gray, not the row tint's lighter shade: it reads as unavailable, like a disabled row.
                    Text(l.title).font(Theme.Font.heading.monospaced()).foregroundStyle(Color.secondary)
                    chips(l, look: .outline)
                    LauncherBlockLine(block: block)
                }
                Spacer()
                if l.name == selection { ThemedIcon(Theme.Icon.done).foregroundStyle(Color.secondary).fontWeight(.semibold) }
                ThemedIcon(Theme.Icon.info).foregroundStyle(Color.secondary)
            }
        }
        .accessibilityHint(Text("Shows how to fix it"))
        .accessibilityIdentifier("launcherPicker.blocked.\(l.name)")
    }

    @ViewBuilder private func chips(_ l: Launcher, look: Chip.Look) -> some View {
        HStack(spacing: Theme.Space.sm) {
            if allowDefault, l.name == selection { Chip(text: String(localized: "Just Once"), look: .tint(Theme.accent)) }
            if l.isCodex { Chip(text: "Codex", look: look) }
            if let m = l.model, !m.isEmpty { Chip(text: m, look: look) }
            if let host = l.baseURL.flatMap({ URL(string: $0)?.host() }) {
                Text(host).font(Theme.Font.label).foregroundStyle(.tertiary).lineLimit(1)
            }
        }
    }
}

/// Why a launcher is grayed out, in one line under it (`LauncherBlock.reason`).
struct LauncherBlockLine: View {
    var block: LauncherBlock

    var body: some View {
        // Not a Label: in a list row its icon takes a column of its own, far from the words.
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
            ThemedIcon(Theme.Icon.error)
            Text(block.reason).lineLimit(2)
        }
        .font(Theme.Font.label)
        .foregroundStyle(Theme.cautionText)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("launcher.blockReason")
    }
}

struct DirectoryBrowser: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var ref: MachineRef
    var start: String
    /// New Folder… names a folder the computer makes when the session starts (a start in Claude's desktop app, #5480).
    var newFolder = false
    var onPick: (String) -> Void
    @State private var naming = false
    @State private var newName = ""
    @State private var list: DirList?
    @State private var path = ""
    @State private var draft = ""
    @State private var error: String?
    @State private var loading = false
    @State private var attempt = 0
    @FocusState private var editing: Bool

    var body: some View {
        List {
            if let list {
                Section {
                    HStack(spacing: Theme.Space.s) {
                        TextField(String(localized: "Enter a path"), text: $draft)
                            .font(Theme.Font.code)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                            .keyboardType(.asciiCapable)
                            .submitLabel(.go)
                            .focused($editing)
                            .onSubmit { go() }
                            .accessibilityIdentifier("dirBrowser.path")
                        if loading {
                            ProgressView()
                        } else if editing, DirectoryPath.resolve(draft, from: list.path) != list.path {
                            Button { go() } label: { ThemedIcon(Theme.Icon.enter) }
                                .accessibilityLabel("Go [New Chat View fa9607]")
                        }
                    }
                    Button {
                        onPick(list.path)
                        dismiss()
                    } label: {
                        Label("Use “\((list.path as NSString).lastPathComponent)”", systemImage: Theme.Icon.successFilled)
                            .font(Theme.Font.heading)
                            .lineLimit(1)
                    }
                    if newFolder {
                        Button {
                            newName = ""
                            naming = true
                        } label: { Label("New Folder…", systemImage: Theme.Icon.newFolder) }
                        .accessibilityIdentifier("dirBrowser.newFolder")
                    }
                } footer: { Text("Edit the path above and press Return to go there; ~ is your home folder") }

                if let error {
                    Section {
                        Label(error, systemImage: Theme.Icon.error)
                            .foregroundStyle(Theme.danger)
                            .accessibilityIdentifier("dirBrowser.error")
                    }
                }

                Section {
                    if let parent = list.parent, !parent.isEmpty {
                        Button { Task { await load(parent) } } label: { Label("Parent Folder", systemImage: Theme.Icon.parentFolder) }
                    }
                    ForEach(list.entries) { e in
                        Button { Task { await load(e.path) } } label: {
                            HStack {
                                ThemedIcon(e.isGit ? Theme.Icon.gitRepository : Theme.Icon.folder).foregroundStyle(e.isGit ? Theme.accent : .secondary)
                                Text(e.name).foregroundStyle(.primary)
                                Spacer()
                                if e.isGit { Chip(text: "git") }
                            }
                        }
                    }
                }
            } else if let error {
                Text(error).foregroundStyle(Theme.danger)
                // Nothing listed yet: the page has no row to tap and no path to edit, only this (#4315).
                if loading {
                    ProgressView().frame(maxWidth: .infinity)
                } else {
                    Button("Retry [Components b8784c]") { Task { await load(start) } }.lineLimit(1)
                        .accessibilityIdentifier("dirBrowser.retry")
                }
            } else {
                ProgressView().frame(maxWidth: .infinity)
            }
        }
        .themedPage()
        .navigationTitle((path as NSString).lastPathComponent.isEmpty ? String(localized: "Folder [Task Views 52daa7]") : (path as NSString).lastPathComponent)
        .navigationBarTitleDisplayMode(.inline)
        .task { await load(start) }
        .alert("New Folder", isPresented: $naming) {
            TextField("Folder Name", text: $newName)
                .textInputAutocapitalization(.never)
                .autocorrectionDisabled()
            Button("Use") {
                if let list, let made = DesktopStart.newFolder(newName, in: list.path) {
                    onPick(made)
                    dismiss()
                }
            }
            .disabled(list.flatMap { DesktopStart.newFolder(newName, in: $0.path) } == nil)
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("Made in “\(((list?.path ?? "") as NSString).lastPathComponent)” when the session starts.")
        }
    }

    private func go() {
        guard let target = DirectoryPath.resolve(draft, from: list?.path ?? "") else { return }
        editing = false
        Task { await load(target) }
    }

    /// The last tap wins; a directory the hub can't list keeps the current one on screen and says why. A start that
    /// can't be listed (a saved directory gone or unreadable) falls back to the home directory, the reason above it.
    private func load(_ p: String) async {
        // No hub for this machine: said, not left as a spinner (#4315).
        guard let api = model.api(ref.group) else { error = String(localized: "Not connected to the hub [App Model 93d955]"); return }
        attempt += 1
        let mine = attempt
        loading = true
        defer { if mine == attempt { loading = false } }
        do {
            let l = try await api.dirs(machine: ref.id, path: p)
            guard mine == attempt else { return }
            withAnimation(Theme.Motion.standard) {
                list = l
                path = l.path
                draft = l.path
                error = nil
            }
        } catch {
            guard mine == attempt else { return }
            // The hub never answered (out of reach, timed out, cut off): there is no reason from it to show, and the home
            // folder would fail the same way. It showed only "Can't open" with an empty path when the hub was out of reach.
            let unreachable = !(error is APIError) && error.isQuiet
            let reason = unreachable ? String(localized: "Can't reach this computer's hub. Try again later.")
                : DirectoryPath.problem((error as? APIError)?.message ?? error.shown ?? "", path: p)
            if list == nil, !p.isEmpty, !unreachable {
                await load("")
                self.error = reason
                return
            }
            withAnimation(Theme.Motion.standard) {
                self.error = reason
                if let list { draft = list.path }
            }
        }
    }
}
