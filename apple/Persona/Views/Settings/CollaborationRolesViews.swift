import PersonaWire
import SwiftUI

/// The role catalog belongs to the current assistant and is only mounted while the Labs trial is on.
struct CollaborationRolesSection: View {
    var roles: ModelRolesModel
    var providers: [ModelProvider]
    @Binding var editing: CollaborationRoleEditSession?
    @State private var workers: [CollaborationRoleRow] = []
    @State private var systemRoles: [CollaborationRoleRow] = []

    var body: some View {
        Group {
            Section {
                if roles.catalog != nil {
                    ForEach(workers) { roleRow($0) }
                    Button {
                        edit(nil)
                    } label: {
                        Label("Add role", systemImage: Theme.Icon.add).lineLimit(1)
                    }
                    .disabled(!roles.canAdd || roles.isWriting)
                    .accessibilityIdentifier("collaboration-role-add")
                }
                if let error = roles.error {
                    LoadProblem(text: error)
                    Button("Retry [Components b8784c]") {
                        Task { await roles.load(force: true) }
                    }
                    .lineLimit(1)
                    .disabled(roles.isLoading || roles.isWriting)
                } else if roles.catalog == nil {
                    ProgressView().frame(maxWidth: .infinity)
                }
            } header: {
                Text("Dispatch roles")
            } footer: {
                if roles.catalog?.canAdd == false {
                    Text("Up to \(ModelRole.customLimit) custom roles. The built-in @supervise role has its own slot.")
                } else if roles.catalog?.supportsRoleDispatch == true {
                    Text("Persona uses the default role when you send work without choosing a role.")
                }
            }
            .onChange(of: roles.catalog, initial: true) { _, _ in updateRows() }
            .onChange(of: providers) { _, _ in updateRows() }
            if !systemRoles.isEmpty {
                Section {
                    ForEach(systemRoles) { roleRow($0) }
                } header: {
                    Text("System roles")
                } footer: {
                    Text("Persona starts these roles automatically in the conversation.")
                }
            }
        }
    }

    private func updateRows() {
        let rows = roles.catalog.map { catalog in
            catalog.roles.sorted { $0.key < $1.key }.map { id, role in
                CollaborationRoleRow(id: id, role: role, providers: providers,
                                     effectiveDefault: id == catalog.effectiveDefaultRole)
            }
        } ?? []
        workers = rows.filter { !$0.isSystem }
        systemRoles = rows.filter(\.isSystem)
    }

    private func roleRow(_ row: CollaborationRoleRow) -> some View {
        Button {
            edit(row.id)
        } label: {
            roleLabel(row)
        }
        .buttonStyle(.plain)
        .disabled(roles.isWriting)
        .accessibilityIdentifier("collaboration-role-\(row.id)")
    }

    private func edit(_ id: String?) {
        guard let catalog = roles.catalog, !roles.isWriting else { return }
        let role = id.flatMap { catalog.roles[$0] }
        guard id == nil ? roles.canAdd : role != nil else { return }
        roles.clearWriteError()
        editing = CollaborationRoleEditSession(
            originalID: id,
            role: role,
            revision: catalog.revision,
            configuredDefault: catalog.supportsRoleDispatch ? id.map { $0 == catalog.defaultRole } ?? false : nil,
            reservedHandles: Set(catalog.roles.keys).union(catalog.roles.values.flatMap(\.aliases))
        )
    }

    private func roleLabel(_ row: CollaborationRoleRow) -> some View {
        HStack(spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                if row.effectiveDefault || row.hasPolicyTags {
                    NameWithChips {
                        Text(row.handle).font(Theme.Font.bodyStrong)
                    } chips: {
                        if row.effectiveDefault {
                            Chip(text: String(localized: "Default [Collaboration Roles]"), compact: true)
                                .accessibilityIdentifier("collaboration-role-default-badge")
                        }
                        if row.readonly {
                            Chip(text: String(localized: "Read-only [Collaboration Roles]"), compact: true)
                                .accessibilityIdentifier("collaboration-role-readonly-badge")
                        }
                        if row.always {
                            Chip(text: String(localized: "Always hands off [Collaboration Roles]"), compact: true)
                                .accessibilityIdentifier("collaboration-role-always-badge")
                        }
                        if row.ordered {
                            Chip(text: String(localized: "Ordered fallback [Collaboration Roles]"), compact: true)
                                .accessibilityIdentifier("collaboration-role-ordered-badge")
                        }
                    }
                } else {
                    Text(row.handle).font(Theme.Font.bodyStrong)
                }
                if let name = row.name {
                    Text(name).font(Theme.Font.label)
                }
                if let description = row.description {
                    Text(description).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(2)
                }
                if !row.modelSummary.isEmpty {
                    Text(row.modelSummary).font(Theme.Font.caption).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if !row.fallbackSummary.isEmpty {
                    Text("Fallbacks: \(row.fallbackSummary)")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            Spacer(minLength: Theme.Space.s)
            ThemedIcon(Theme.Icon.disclosure)
                .font(Theme.Font.caption)
                .foregroundStyle(.tertiary)
                .accessibilityHidden(true)
        }
        .padding(.vertical, Theme.Space.xxs)
        .tapTargetHeight()
        .contentShape(.rect)
        .accessibilityElement(children: .combine)
    }
}

private struct CollaborationRoleRow: Identifiable {
    var id: String
    var handle: String
    var isSystem: Bool
    var effectiveDefault: Bool
    var name: String?
    var description: String?
    var modelSummary: String
    var fallbackSummary: String
    var readonly: Bool
    var always: Bool
    var ordered: Bool
    var hasPolicyTags: Bool { readonly || always || ordered }

    init(id: String, role: ModelRole, providers: [ModelProvider], effectiveDefault: Bool) {
        self.id = id
        handle = "@\(id)"
        isSystem = role.isSystem(id: id)
        self.effectiveDefault = effectiveDefault && !isSystem
        name = role.displayName == id ? nil : ModelProfilesLogic.trim(role.displayName)
        description = ModelProfilesLogic.trim(role.description)
        readonly = !isSystem && role.readonly
        always = !isSystem && role.delegation == .always
        ordered = !isSystem && !role.fallbacks.isEmpty && role.fallbackPolicy == .ordered
        let primary = Self.bindingLabel(role.primary, resolved: role.effectiveResolved, providers: providers)
        let inherited = String(localized: "Inherits main chat settings")
        modelSummary = role.inherited ? [inherited, primary].filter { !$0.isEmpty }.joined(separator: " · ") : primary
        fallbackSummary = role.inherited ? "" : role.fallbacks.map {
            Self.bindingLabel($0, resolved: nil, providers: providers)
        }.filter { !$0.isEmpty }.joined(separator: " → ")
    }

    private static func bindingLabel(_ binding: ModelExecutionCandidate, resolved: ResolvedBinding?, providers: [ModelProvider]) -> String {
        let providerID = ModelProfilesLogic.trim(resolved?.provider)
            ?? ModelProfilesLogic.trim(binding.launcher).map { "launcher.\($0)" }
        let selected = providerID.map {
            ModelProviderLabels.roleSources(providers, selectedID: $0, selectedName: resolved?.providerName)
        } ?? []
        let provider = selected.first { $0.id == providerID }
        let agent = provider.map(ModelProviderLabels.agent)
        let source = provider.flatMap { provider in
            ModelProviderLabels.sourceLabels(selected.filter { ModelProviderLabels.agent($0) == agent })[provider.id]
        }
        // One typed local per part: Swift 6.2 (Xcode 26.0) gave up type-checking them as a single array literal.
        let runtimeName: String? = agent ?? ModelProfilesLogic.trim(binding.runtime)
        let engine: String? = runtimeName.map(AssistantModelChoice.otherEngineName)
        let providerName: String? = ModelProfilesLogic.trim(resolved?.providerName)
        let channel: String? = source ?? providerName ?? ModelProfilesLogic.trim(binding.channel)
        let resolvedModel: String? = ModelProfilesLogic.trim(resolved?.modelName) ?? ModelProfilesLogic.trim(resolved?.model)
        let modelName: String? = resolvedModel ?? ModelProfilesLogic.trim(binding.model) ?? ModelProfilesLogic.trim(provider?.model)
        let effortName: String = resolved?.effort ?? binding.effort
        let effort: String? = ModelConfigurationModel.resolvedEffortDisplay(effortName)
        let speed: String? = binding.speed.isEmpty || binding.speed == "standard"
            ? nil : ModelProfilesLogic.tierSpeedLabel(binding.speed)
        let parts: [String?] = [engine, channel, modelName, effort, speed]
        return parts.compactMap { $0 }.joined(separator: " · ")
    }
}

struct CollaborationRoleEditSession: Identifiable {
    var originalID: String?
    var role: ModelRole?
    var revision: Int64
    var configuredDefault: Bool?
    var reservedHandles: Set<String>

    var id: String { originalID ?? "" }
    var isSystem: Bool { role?.isSystem(id: id) == true }
    var fixedIdentity: Bool { isSystem || role?.isBuiltIn(id: id) == true }
}

struct CollaborationRoleEditor: View {
    let session: CollaborationRoleEditSession
    let roles: ModelRolesModel
    let providers: [ModelProvider]
    let api: APIClient?
    let onClose: () -> Void
    let onChanged: () async -> Void

    @State private var draft: CollaborationRoleDraft
    @State private var makeDefault: Bool
    @State private var fallbacksOpen = false
    @State private var confirmingDelete = false
    @State private var problem: CollaborationRoleDraft.Problem?
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    init(
        session: CollaborationRoleEditSession, roles: ModelRolesModel, providers: [ModelProvider], api: APIClient?,
        onClose: @escaping () -> Void, onChanged: @escaping () async -> Void
    ) {
        self.session = session
        self.roles = roles
        self.providers = providers
        self.api = api
        self.onClose = onClose
        self.onChanged = onChanged
        _draft = State(initialValue: CollaborationRoleDraft(id: session.originalID, role: session.role))
        _makeDefault = State(initialValue: session.configuredDefault ?? false)
    }

    private var stale: Bool { roles.catalog?.revision != session.revision }
    private var disabled: Bool { roles.isWriting || stale }
    private var canSetDefault: Bool {
        session.configuredDefault != nil && roles.catalog?.supportsRoleDispatch == true
            && !session.isSystem && draft.cleanedHandle != ModelRole.supervise
    }

    var body: some View {
        NavigationStack {
            SettingsForm {
                notices
                identityFields
                Section("Usage description") {
                    TextField("When to use this role", text: $draft.description)
                        .accessibilityIdentifier("collaboration-role-description")
                }
                executionFields
                policyFields
                Section("Role instructions (optional)") {
                    TextField("Instructions for this role", text: $draft.prompt, axis: .vertical)
                        .lineLimit(2...5)
                        .accessibilityIdentifier("collaboration-role-prompt")
                }
                if !session.fixedIdentity, session.originalID != nil {
                    Section {
                        Button("Delete role", systemImage: Theme.Icon.delete, role: .destructive) {
                            confirmingDelete = true
                        }
                        .lineLimit(1)
                        .accessibilityIdentifier("collaboration-role-delete")
                    }
                }
            }
            .disabled(disabled)
            .themedPage()
            .detailTitle(session.originalID == nil ? String(localized: "Add role") : String(localized: "Edit role"))
            .navigationBarTitleDisplayMode(.inline)
            .pageToolbar {
                SheetClose(disabled: roles.isWriting, action: onClose)
                SheetConfirm(id: "collaboration-role-save", name: String(localized: "Save"), disabled: disabled, busy: roles.isWriting) {
                    save()
                }
            }
            .accessibleConfirmationDialog(
                "Delete @\(session.id)?",
                isPresented: $confirmingDelete,
                titleVisibility: .visible
            ) {
                Button("Delete role", role: .destructive) { delete() }
            }
        }
        .interactiveDismissDisabled(roles.isWriting)
    }

    @ViewBuilder
    private var notices: some View {
        if let error = stale ? ModelRolesModel.conflictMessage : problem?.text ?? roles.writeError {
            Section { LoadProblem(text: error).accessibilityIdentifier("collaboration-role-error") }
        }
        if session.isSystem {
            Section {
                Text("Persona starts this role automatically when it needs to check work in this conversation. To assign a task, choose a dispatch role.")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .accessibilityIdentifier("collaboration-role-system-notice")
            }
        }
    }

    private var identityFields: some View {
        Section("Role name") {
            TextField("@handle", text: $draft.handle)
                .font(Theme.Font.body.monospaced())
                .textInputAutocapitalization(.never)
                .autocorrectionDisabled()
                .disabled(session.fixedIdentity)
                .accessibilityIdentifier("collaboration-role-handle")
            TextField("Display name (optional)", text: $draft.displayName)
                .accessibilityIdentifier("collaboration-role-display-name")
            if canSetDefault {
                Toggle("Set as default dispatch role", isOn: $makeDefault)
                    .accessibilityIdentifier("collaboration-role-default")
            }
        }
    }

    private var executionFields: some View {
        Section("Model setup") {
            if session.isSystem {
                Toggle("Inherit main chat settings", isOn: $draft.inherit)
                    .accessibilityIdentifier("collaboration-role-inherit")
            }
            if !draft.inherit {
                if !draft.fallbacks.isEmpty {
                    Text("Primary setup").font(Theme.Font.labelStrong)
                }
                CollaborationRoleBindingFields(
                    candidate: $draft.primary,
                    providers: providers,
                    resolved: session.role?.effectiveResolved,
                    api: api,
                    identifier: "collaboration-role-primary"
                )
                if !draft.fallbacks.isEmpty {
                    DisclosureSection(isExpanded: $fallbacksOpen) {
                        ForEach($draft.fallbacks) { $fallback in
                            if let index = draft.fallbacks.firstIndex(where: { $0.id == fallback.id }) {
                                fallbackHeading(fallback.id, at: index)
                                CollaborationRoleBindingFields(
                                    candidate: $fallback.candidate,
                                    providers: providers,
                                    api: api,
                                    identifier: "collaboration-role-fallback-\(index)"
                                )
                            }
                        }
                    } label: {
                        Text("Fallback choices (\(draft.fallbacks.count))").tapTargetHeight()
                            .accessibilityIdentifier("collaboration-role-fallbacks")
                    }
                    .transaction { if reduceMotion { $0.disablesAnimations = true } }
                    if let issue = draft.diversityIssue {
                        Text(issue == .source
                             ? String(localized: "Every fallback uses the same source. A different source is more resilient.")
                             : String(localized: "Every fallback uses the same model. A different model is more resilient."))
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .accessibilityIdentifier("collaboration-role-fallback-diversity")
                    }
                    Text("Persona tries the fallbacks in order if the primary setup is unavailable.")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                Button {
                    draft.fallbacks.append(.init(candidate: ModelExecutionCandidate()))
                    fallbacksOpen = true
                } label: {
                    Label("Add fallback", systemImage: Theme.Icon.add).lineLimit(1)
                }
                .disabled(draft.fallbacks.count >= CollaborationRoleDraft.maxFallbacks)
                .accessibilityIdentifier("collaboration-role-add-fallback")
            }
        }
    }

    /// How a dispatched Agent runs and hands work off, and the role-level read-only boundary. Only a custom role
    /// (never the built-in supervision role, never an inherited one) carries these.
    @ViewBuilder private var policyFields: some View {
        if !session.isSystem, !draft.inherit {
            Section {
                if !draft.fallbacks.isEmpty {
                    Picker("Fallback strategy", selection: $draft.candidatePolicy) {
                        Text("Quota-aware (pace)").tag(ModelRolePolicy.FallbackPolicy.pace)
                        Text("Strict order (ordered)").tag(ModelRolePolicy.FallbackPolicy.ordered)
                    }
                    .lineLimit(1)
                    .accessibilityIdentifier("collaboration-role-fallback-strategy")
                    Text(draft.candidatePolicy == .pace
                         ? String(localized: "Pace picks the fallback with the most quota headroom. Order follows the list above.")
                         : String(localized: "Order tries the primary setup first and each fallback in turn while its quota holds."))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                Picker("Delegation", selection: $draft.delegationMode) {
                    Text("Prefer the conversation").tag(ModelRolePolicy.DelegationMode.prefer)
                    Text("Always hand off").tag(ModelRolePolicy.DelegationMode.always)
                }
                .lineLimit(1)
                .accessibilityIdentifier("collaboration-role-delegation")
                if draft.delegationMode == .always {
                    Text("Work this role covers is handed to an Agent instead of being done in the conversation.")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                Toggle("Read-only role", isOn: $draft.readonly)
                    .accessibilityIdentifier("collaboration-role-readonly")
                Text("Every dispatch on this role runs read-only. The runtime enforces it, so a write request is refused.")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                if !permissionOptions.isEmpty {
                    Picker("Role permission", selection: Binding(
                        get: { displayedPermission },
                        set: { draft.primary.permissionMode = $0.isEmpty ? nil : $0 }
                    )) {
                        Text("Follow default [Model Profiles]").tag("")
                        ForEach(permissionChoices, id: \.self) { mode in
                            Text(ModelProfilesLogic.permissionModeLabel(mode)).tag(mode)
                        }
                    }
                    .lineLimit(1)
                    .disabled(draft.readonly)
                    .accessibilityIdentifier("collaboration-role-permission")
                    if draft.readonly {
                        Text("Read-only roles run in Plan. The runtime enforces this permission as an upper bound.")
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .accessibilityIdentifier("collaboration-role-readonly-permission-hint")
                    } else {
                        Text("Manage role tool permissions in Settings › Permissions. [Agent Permissions]")
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    }
                } else if draft.readonly {
                    Text("Read-only roles run in Plan. The runtime enforces this permission as an upper bound.")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .accessibilityIdentifier("collaboration-role-readonly-permission-hint")
                }
            } header: {
                Text("Role policy")
            } footer: {
                Text("Older hubs ignore these fields and keep the saved role unchanged.")
                    .font(Theme.Font.caption)
            }
            .onChange(of: draft.readonly) { _, on in
                if on {
                    draft.primary.permissionMode = readonlyPermission.isEmpty ? nil : readonlyPermission
                    // A write permission on a fallback cannot be edited here; save clears it, so clear it in the draft
                    // too and let the user save without a validation stop.
                    for index in draft.fallbacks.indices
                    where !ModelRolePolicy.isReadonlyPermission(draft.fallbacks[index].candidate.permissionMode) {
                        draft.fallbacks[index].candidate.permissionMode = nil
                    }
                }
            }
        }
    }

    /// The permission modes the primary source accepts. A backend with no mode choice has no picker; the role then
    /// leaves the permission to the runtime.
    private var permissionOptions: [String] {
        guard let provider = providers.first(where: { $0.id == "launcher." + draft.primary.launcher }) else {
            return ModelProfileRules.permissionModes
        }
        guard let listed = provider.permissionModes else { return ModelProfileRules.permissionModes }
        return listed.count < 2 ? [] : listed
    }

    private var permissionChoices: [String] {
        let options = draft.readonly ? permissionOptions.filter { $0 == "plan" } : permissionOptions
        guard let current = draft.primary.permissionMode, !current.isEmpty, !options.contains(current) else { return options }
        return options + [current]
    }

    private var readonlyPermission: String { permissionOptions.contains("plan") ? "plan" : "" }

    private var displayedPermission: String {
        draft.readonly ? readonlyPermission : (draft.primary.permissionMode ?? "")
    }

    private func fallbackHeading(_ id: UUID, at index: Int) -> some View {
        HStack {
            Text("Fallback \(index + 1)").font(Theme.Font.labelStrong)
            Spacer()
            Menu {
                Button("Move Up", systemImage: Theme.Icon.up) { draft.moveFallback(id, by: -1) }
                    .disabled(index == 0)
                Button("Move Down", systemImage: Theme.Icon.down) { draft.moveFallback(id, by: 1) }
                    .disabled(index + 1 == draft.fallbacks.count)
                Button("Delete", systemImage: Theme.Icon.delete, role: .destructive) {
                    draft.fallbacks.removeAll { $0.id == id }
                }
            } label: {
                Label("Edit fallback \(index + 1)", systemImage: Theme.Icon.moreMenu)
                    .labelStyle(.iconOnly)
                    .tapTargetFrame()
            }
        }
    }

    private func save() {
        guard !disabled else { return }
        problem = draft.validate(originalID: session.originalID, role: session.role, reservedHandles: session.reservedHandles)
        guard problem == nil else { return }
        let id = draft.cleanedHandle
        let defaultChange = canSetDefault && makeDefault != session.configuredDefault ? makeDefault : nil
        let update = draft.update(revision: session.revision, originalID: session.originalID, makeDefault: defaultChange,
                                  readonlyPermission: readonlyPermission, system: session.isSystem)
        Task {
            if await roles.save(id: id, input: update) {
                Haptics.success()
                await onChanged()
            } else {
                Haptics.error()
            }
        }
    }

    private func delete() {
        guard !disabled, !session.fixedIdentity, let id = session.originalID else { return }
        problem = nil
        Task {
            if await roles.delete(id: id, revision: session.revision) {
                Haptics.success()
                await onChanged()
            } else {
                Haptics.error()
            }
        }
    }
}

private struct CollaborationRoleBindingFields: View {
    private struct AgentOption: Identifiable {
        var id: String
        var title: String
        var sources: [ModelProvider]
        var sourceLabels: [String: String]
    }

    @Binding var candidate: ModelExecutionCandidate
    var providers: [ModelProvider]
    var resolved: ResolvedBinding?
    var api: APIClient?
    var identifier: String

    @State private var modelList: LauncherModels?
    @State private var listFor: String?
    @State private var loading = false
    @State private var loadError: String?
    @State private var listRequest: UUID?
    @State private var agents: [AgentOption] = []

    private var providerID: String { candidate.launcher.isEmpty ? "" : "launcher.\(candidate.launcher)" }
    private var selectedAgent: AgentOption? { agents.first { $0.sources.contains { $0.id == providerID } } }
    private var selectedSource: ModelProvider? { selectedAgent?.sources.first { $0.id == providerID } }

    var body: some View {
        let provider = selectedSource
        let resolution = resolved?.provider == providerID ? resolved : nil
        let inheritedModel = provider?.model ?? resolution?.model ?? ""
        let list = listFor == providerID ? modelList : nil
        let agent = ModelProfilesLogic.effortAgent(providerID: providerID, provider: provider, catalog: list)
        let effortModel = candidate.model.isEmpty ? inheritedModel : candidate.model

        Picker("Agent", selection: Binding(
            get: { selectedAgent?.id ?? "" },
            set: { agentID in
                guard selectedAgent?.id != agentID,
                      let firstSource = agents.first(where: { $0.id == agentID })?.sources.first else { return }
                selectSource(firstSource.id)
            }
        )) {
            if selectedAgent == nil {
                Text("Choose an Agent").tag("").disabled(true)
            }
            ForEach(agents) { option in
                Text(option.title).tag(option.id)
            }
        }
        .pickerStyle(.navigationLink)
        .disabled(agents.isEmpty)
        .accessibilityIdentifier("\(identifier)-agent")
        .onChange(of: providers, initial: true) { _, _ in updateAgents() }
        .onChange(of: providerID) { _, _ in updateAgents() }
        .task(id: providerID) { await loadList(for: providerID) }

        // Use a closure to avoid the Xcode 26.0 IRGen crash on isolated method values (docs/lessons/ios.md, #4157).
        Picker("Source", selection: Binding(get: { selectedSource?.id ?? "" }, set: { selectSource($0) })) {
            if let selectedAgent {
                ForEach(selectedAgent.sources) { source in
                    Text(selectedAgent.sourceLabels[source.id] ?? source.name).tag(source.id)
                }
            } else {
                Text("Choose an Agent").tag("").disabled(true)
            }
        }
        .pickerStyle(.navigationLink)
        .disabled(selectedAgent == nil)
        .accessibilityIdentifier("\(identifier)-source")

        if !providerID.isEmpty {
            SettingsLauncherModelField(
                list: list,
                loading: listFor != providerID || loading,
                error: listFor == providerID ? loadError : nil,
                model: Binding(
                    get: { candidate.model },
                    set: { model in
                        candidate.model = model
                        if OrchestratorModelLogic.isOrchestratorModelID(model) {
                            candidate.effort = ""
                        } else if !model.isEmpty {
                            candidate.orchestrator = nil
                        }
                    }
                ),
                inheritedModel: inheritedModel,
                defaultLabel: String(localized: "Follow default [Model Profiles]"),
                accessibilityPrefix: "\(identifier)-model",
                refresh: { await loadList(for: providerID, refresh: true) }
            )
            if !OrchestratorModelLogic.isOrchestratorModelID(effortModel) {
                let efforts = ModelConfigurationModel.filteredEffortLevels(
                    for: effortModel, in: list, resolved: resolution, currentEffort: candidate.effort,
                    fallbackEfforts: ModelProfilesLogic.defaultEffortLevels(agent: agent)
                )
                let defaultEffort = ModelConfigurationModel.resolvedDefaultEffort(for: effortModel, in: list, resolved: resolution)
                Picker("Thinking Effort", selection: $candidate.effort) {
                    Text(ModelConfigurationModel.followDefaultEffortLabel(defaultEffort)).tag("")
                    ForEach(efforts, id: \.self) { effort in
                        Text(ModelConfigurationModel.resolvedEffortDisplay(effort) ?? effort).tag(effort)
                    }
                }
                .lineLimit(1)
                .accessibilityIdentifier("\(identifier)-effort")
            }
            Picker("Speed [Model Profiles]", selection: Binding(
                get: { candidate.speed == "standard" ? "" : candidate.speed },
                set: { candidate.speed = $0 }
            )) {
                ForEach(ModelProfileRules.tierSpeeds, id: \.self) { speed in
                    Text(ModelProfilesLogic.tierSpeedLabel(speed)).tag(speed)
                }
            }
            .lineLimit(1)
            .accessibilityIdentifier("\(identifier)-speed")
        }
    }

    private func updateAgents() {
        let choices = ModelProviderLabels.roleSources(providers, selectedID: providerID,
                                                       selectedName: resolved?.provider == providerID ? resolved?.providerName : nil)
        var order: [String] = []
        var sourcesByAgent: [String: [ModelProvider]] = [:]
        for provider in choices {
            let agent = ModelProviderLabels.agent(provider)
            if sourcesByAgent[agent] == nil { order.append(agent) }
            sourcesByAgent[agent, default: []].append(provider)
        }
        agents = order.compactMap { id in
            guard let sources = sourcesByAgent[id] else { return nil }
            return AgentOption(id: id, title: AssistantModelChoice.otherEngineName(id), sources: sources,
                               sourceLabels: ModelProviderLabels.sourceLabels(sources))
        }
    }

    private func selectSource(_ provider: String) {
        let launcher = ModelProviderLabels.launcherID(provider)
        guard !launcher.isEmpty, candidate.launcher != launcher else { return }
        candidate = ModelExecutionCandidate(launcher: launcher)
    }

    private func loadList(for provider: String, refresh: Bool = false) async {
        let request = UUID()
        listRequest = request
        guard !provider.isEmpty, let api else {
            listFor = provider
            modelList = nil
            loadError = nil
            loading = false
            return
        }
        if listFor != provider { modelList = nil }
        listFor = provider
        loadError = nil
        loading = true
        defer { if listRequest == request { loading = false } }
        do {
            let list = try await api.providerModels(provider, refresh: refresh)
            guard !Task.isCancelled, listRequest == request, providerID == provider else { return }
            modelList = list
        } catch {
            guard !Task.isCancelled, listRequest == request, providerID == provider else { return }
            loadError = error.shown ?? String(localized: "Can't reach the hub")
        }
    }
}
