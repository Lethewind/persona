#if os(iOS) && canImport(PersonaIntegrations)
import PersonaIntegrations
import PersonaWire
import SwiftUI

/// Sheet editor for Channel routing and full Extension configuration, with 409 `settings_moved`
/// conflict preservation, explicit refresh, and "Use Latest" vs "Merge Keeping Local Edits" recovery
/// (`docs/apple/integrations.md`).
struct IntegrationEditorSheet: View {
    let store: IntegrationsStore
    let editor: IntegrationEditorState
    let onSaved: () async -> Void

    @State private var saveSucceeded = false

    private var title: String {
        switch editor.ref.kind {
        case .channel: String(localized: "Channel Routing [Integrations Editor]")
        case .extension: String(localized: "Extension Configuration [Integrations Editor]")
        default: String(localized: "Edit Settings [Integrations Editor]")
        }
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("IntegrationEditorSheet")
        #endif
        NavigationStack {
            SettingsForm {
                if let conflict = editor.conflict {
                    IntegrationConflictSection(
                        editor: editor,
                        conflict: conflict,
                        onRefresh: {
                            Task { await store.send(.refreshEditor(editor.ref)) }
                        },
                        onUseLatest: {
                            Task { await store.send(.resolveConflict(editor.ref, .useLatest)) }
                        },
                        onMerge: { mergedDraft in
                            Task { await store.send(.resolveConflict(editor.ref, .merge(mergedDraft))) }
                        }
                    )
                }

                if editor.conflict == nil, let failure = editor.failure {
                    Section {
                        HStack(alignment: .top, spacing: Theme.Space.s) {
                            ThemedIcon(Theme.Icon.error)
                                .foregroundStyle(Theme.danger)
                            Text(IntegrationsPresentation.failureMessage(failure))
                                .font(Theme.Font.label)
                                .foregroundStyle(Theme.danger)
                                .textSelection(.enabled)
                        }
                    }
                    .accessibilityIdentifier("integration-editor-error")
                }

                if saveSucceeded, editor.draft == nil, editor.conflict == nil, editor.failure == nil {
                    Section {
                        HStack(spacing: Theme.Space.s) {
                            ThemedIcon(Theme.Icon.successFilled)
                                .foregroundStyle(Theme.positive)
                            Text("Settings saved. [Integrations Editor]")
                                .font(Theme.Font.label)
                                .foregroundStyle(Theme.positive)
                        }
                    }
                    .accessibilityIdentifier("integration-editor-saved")
                }

                if let base = editor.base {
                    if base.readOnly {
                        Section {
                            HStack(alignment: .top, spacing: Theme.Space.s) {
                                ThemedIcon(Theme.Icon.permissions)
                                    .foregroundStyle(.secondary)
                                Text("These settings are read-only and managed in configuration files on the hub. [Integrations Editor]")
                                    .font(Theme.Font.label)
                                    .foregroundStyle(.secondary)
                            }
                        }
                        .accessibilityIdentifier("integration-editor-readonly")
                    }

                    switch editor.ref.kind {
                    case .channel:
                        ChannelRoutingEditorContent(
                            store: store,
                            editor: editor,
                            base: base
                        )
                    case .extension:
                        ExtensionConfigEditorContent(
                            store: store,
                            editor: editor,
                            base: base
                        )
                    default:
                        EmptyView()
                    }

                    if editor.draft != nil, editor.conflict == nil {
                        Section {
                            Button(role: .destructive) {
                                saveSucceeded = false
                                Task { await store.send(.discardDraft(editor.ref)) }
                            } label: {
                                Text("Discard Unsaved Changes [Integrations Editor]").lineLimit(1)
                            }
                            .disabled(editor.activity != .idle)
                            .accessibilityIdentifier("integration-editor-discard")
                        }
                    }
                } else if editor.activity == .reading {
                    Section {
                        HStack(spacing: Theme.Space.m) {
                            ProgressView()
                            Text("Loading current settings… [Integrations Editor]")
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                        }
                        .padding(.vertical, Theme.Space.s)
                    }
                } else {
                    Section {
                        Button {
                            Task { await store.send(.refreshEditor(editor.ref)) }
                        } label: {
                            Label { Text("Retry").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.retry) }
                        }
                        .themedButton()
                        .accessibilityIdentifier("integration-editor-reload")
                    }
                }
            }
            .accessibilityIdentifier("integration-editor-form")
            .themedGroupedPage()
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(id: "integration-editor-close") {
                    Task { await store.send(.closeEditor(editor.ref)) }
                }
                ToolbarItem(placement: .confirmationAction) {
                    if editor.activity == .saving {
                        ProgressView()
                            .accessibilityIdentifier("integration-editor-saving")
                    } else {
                        Button {
                            saveSucceeded = false
                            Task {
                                let previousRevision = editor.base?.revision
                                await store.send(.save(editor.ref))
                                if let latest = store.viewState.editor,
                                   latest.draft == nil,
                                   latest.conflict == nil,
                                   latest.failure == nil,
                                   (previousRevision == nil || latest.base?.revision != previousRevision || latest.base != nil) {
                                    saveSucceeded = true
                                    await onSaved()
                                }
                            }
                        } label: {
                            Text("Save").lineLimit(1)
                        }
                        .disabled(!editor.canSave)
                        .accessibilityIdentifier("integration-editor-save")
                    }
                }
            }
            .onChange(of: editor.draft) { _, newDraft in
                if newDraft != nil { saveSucceeded = false }
            }
        }
    }
}

// MARK: - 409 settings_moved Conflict Recovery Banner

private struct IntegrationConflictSection: View {
    let editor: IntegrationEditorState
    let conflict: IntegrationConflict
    let onRefresh: () -> Void
    let onUseLatest: () -> Void
    let onMerge: (IntegrationDraft) -> Void

    var body: some View {
        Section {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.error)
                        .foregroundStyle(Theme.caution)
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text("Settings Changed Elsewhere [Integrations Conflict]")
                            .font(Theme.Font.bodyStrong)
                            .foregroundStyle(Theme.cautionText)
                        Text("Your unsaved edits are still preserved here. Refresh the latest values from the hub, then choose how to continue before saving again. [Integrations Conflict]")
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                }

                if let failure = editor.failure {
                    Text(IntegrationsPresentation.failureMessage(failure))
                        .font(Theme.Font.label)
                        .foregroundStyle(Theme.danger)
                        .textSelection(.enabled)
                        .accessibilityIdentifier("integration-conflict-refresh-error")
                }

                if let latest = conflict.latest {
                    conflictSummary(latest: latest)
                    if latest.readOnly {
                        Text("The latest settings on the hub are read-only, so local edits can't be merged. Adopt the latest values to continue. [Integrations Conflict]")
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                    HStack(spacing: Theme.Space.s) {
                        Button(action: onUseLatest) {
                            Text("Use Latest [Integrations Conflict]")
                                .lineLimit(1)
                                .minimumScaleFactor(0.85)
                        }
                        .themedButton()
                        .disabled(editor.activity != .idle)
                        .accessibilityIdentifier("integration-conflict-use-latest")

                        if !latest.readOnly, let merged = computedMergeDraft(latest: latest) {
                            Button { onMerge(merged) } label: {
                                Text("Merge Local Edits [Integrations Conflict]")
                                    .lineLimit(1)
                                    .minimumScaleFactor(0.85)
                            }
                            .themedButton()
                            .disabled(editor.activity != .idle)
                            .accessibilityIdentifier("integration-conflict-merge")
                        }
                    }
                } else {
                    Button(action: onRefresh) {
                        if editor.activity == .reading {
                            ProgressView()
                        } else {
                            Label {
                                Text("Refresh Latest [Integrations Conflict]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.retry)
                            }
                        }
                    }
                    .themedButton()
                    .disabled(editor.activity != .idle)
                    .accessibilityIdentifier("integration-conflict-refresh")
                }
            }
            .padding(.vertical, Theme.Space.xs)
        } header: {
            SettingsHeading(String(localized: "Save Conflict [Integrations Conflict]"))
        }
        .accessibilityIdentifier("integration-conflict-banner")
    }

    @ViewBuilder
    private func conflictSummary(latest: IntegrationSettings) -> some View {
        switch editor.ref.kind {
        case .extension:
            let changed = ExtensionConfigMerge.remoteChangedKeys(
                originalBase: editor.base?.configuration ?? [:],
                latestBase: latest.configuration ?? [:]
            )
            if !changed.isEmpty {
                let list = changed.joined(separator: ", ")
                Text(String(localized: "Updated remotely: \(list) [Integrations Conflict]"))
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
            } else {
                Text("Latest configuration loaded from the hub. [Integrations Conflict]")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
            }
        case .channel:
            Text("Latest channel routing loaded from the hub. [Integrations Conflict]")
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
        default:
            EmptyView()
        }
    }

    private func computedMergeDraft(latest: IntegrationSettings) -> IntegrationDraft? {
        guard let currentDraft = editor.draft else { return nil }
        switch currentDraft {
        case .channel(let edit):
            return .channel(ChannelSettingsSnapshot.mergeDraft(edit, onto: latest))
        case .extensionConfiguration(let localConfig):
            let merged = ExtensionConfigMerge.threeWayMerge(
                originalBase: editor.base?.configuration ?? [:],
                localDraft: localConfig,
                latestBase: latest.configuration ?? [:]
            )
            return .extensionConfiguration(merged)
        }
    }
}

// MARK: - Channel Routing Editor

private struct ChannelRoutingEditorContent: View {
    @Environment(AppModel.self) private var model
    let store: IntegrationsStore
    let editor: IntegrationEditorState
    let base: IntegrationSettings

    @State private var snapshot: ChannelSettingsSnapshot

    init(store: IntegrationsStore, editor: IntegrationEditorState, base: IntegrationSettings) {
        self.store = store
        self.editor = editor
        self.base = base
        _snapshot = State(initialValue: ChannelSettingsSnapshot(settings: base))
    }

    private var editDisabled: Bool {
        base.readOnly || editor.conflict != nil || editor.activity != .idle
    }

    private var draftPatch: ChannelRoutingEdit {
        if case .channel(let edit) = editor.draft { return edit }
        return ChannelRoutingEdit()
    }

    private var effectiveEnabled: Bool {
        draftPatch.enabled ?? snapshot.enabled
    }

    private var effectiveTargetTag: String {
        if let target = draftPatch.target {
            switch target {
            case .main: return "main"
            case .new: return "new"
            case .conversation(let m, let s): return "c:\(m)/\(s)"
            }
        }
        return snapshot.savedTarget.tag
    }

    private var effectiveThreadMode: ChannelThreadMode {
        draftPatch.threadMode ?? snapshot.threadMode ?? .channelDefault
    }

    private var effectiveIdleHours: Int {
        draftPatch.threadIdleHours ?? snapshot.threadIdleHours ?? 0
    }

    var body: some View {
        Group {
            Section {
                Toggle(isOn: Binding(
                    get: { effectiveEnabled },
                    set: { value in
                        var next = draftPatch
                        next.enabled = value == snapshot.enabled ? nil : value
                        commit(next)
                    }
                )) {
                    Text("Enabled").lineLimit(1)
                }
                .disabled(editDisabled)
                .accessibilityIdentifier("integration-channel-enabled")
            } header: {
                SettingsHeading(snapshot.name)
            }

            Section {
                Picker(selection: Binding(
                    get: { effectiveTargetTag },
                    set: { tag in
                        guard let destination = ChannelTargetKindSelection.fromTag(tag) else { return }
                        var next = draftPatch
                        next.target = destination == snapshot.savedTarget.destination ? nil : destination
                        commit(next)
                    }
                )) {
                    Text("Main Chat").tag("main")
                    Text("New chat (starts with the next message)").tag("new")
                    ForEach(conversationChoices(snapshot: snapshot)) { choice in
                        Text(choice.title).lineLimit(1).tag(choice.tag)
                    }
                    if case .agent(let agentTitle) = snapshot.savedTarget {
                        Text(agentTitle?.isEmpty == false ? "Agent · " + agentTitle! : String(localized: "An agent"))
                            .lineLimit(1)
                            .tag("agent")
                    }
                } label: {
                    Text("Send Messages To").lineLimit(1)
                }
                .disabled(editDisabled)
                .accessibilityIdentifier("integration-channel-target")

                if let overrideMode = snapshot.targetOverrideMode {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        ThemedIcon(Theme.Icon.info)
                            .foregroundStyle(Theme.accent)
                        Text(ChannelSettingsSnapshot.targetOverrideDescription(overrideMode))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                    .accessibilityIdentifier("integration-channel-target-override")
                }
            } header: {
                SettingsHeading(String(localized: "Saved Default Destination [Integrations Channel]"))
            }

            if snapshot.supportsThreadMode || snapshot.supportsThreadIdleHours {
                Section {
                    if snapshot.supportsThreadMode {
                        Picker(selection: Binding(
                            get: { effectiveThreadMode },
                            set: { mode in
                                var next = draftPatch
                                next.threadMode = mode == snapshot.threadMode ? nil : mode
                                if mode == .channelDefault {
                                    next.threadIdleHours = nil
                                }
                                commit(next)
                            }
                        )) {
                            ForEach(ChannelThreadMode.all, id: \.self) { mode in
                                Text(ChannelSettingsSnapshot.threadModeTitle(mode)).tag(mode)
                            }
                            if case .unknown = effectiveThreadMode {
                                Text(ChannelSettingsSnapshot.threadModeTitle(effectiveThreadMode)).tag(effectiveThreadMode)
                            }
                        } label: {
                            Text("Thread Routing [Integrations Channel]").lineLimit(1)
                        }
                        .disabled(editDisabled)
                        .accessibilityIdentifier("integration-channel-thread-mode")
                    }

                    if snapshot.showsThreadIdleHours(for: effectiveThreadMode) {
                        Stepper(value: Binding(
                            get: { effectiveIdleHours },
                            set: { hours in
                                var next = draftPatch
                                let savedHours = snapshot.threadIdleHours ?? 0
                                next.threadIdleHours = hours == savedHours ? nil : hours
                                commit(next)
                            }
                        ), in: 0...ChannelSettingsSnapshot.maxThreadIdleHours) {
                            LabeledContent(String(localized: "Thread Idle Hours [Integrations Channel]")) {
                                Text(verbatim: "\(effectiveIdleHours)")
                                    .font(Theme.Font.body.monospacedDigit())
                                    .foregroundStyle(.secondary)
                            }
                        }
                        .disabled(editDisabled)
                        .accessibilityIdentifier("integration-channel-idle-hours")
                    }
                } header: {
                    SettingsHeading(String(localized: "Threads [Integrations Channel]"))
                } footer: {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        if snapshot.supportsThreadMode {
                            Text(ChannelSettingsSnapshot.threadModeDescription(effectiveThreadMode))
                        }
                        if snapshot.showsThreadIdleHours(for: effectiveThreadMode) {
                            Text("0 uses the default 30-day inactivity window. [Integrations Channel]")
                        }
                    }
                }
            }

            if !snapshot.features.isEmpty {
                Section {
                    ForEach(snapshot.features) { feature in
                        let currentValue = draftPatch.features?[feature.id] ?? feature.enabled
                        Toggle(isOn: Binding(
                            get: { currentValue },
                            set: { on in
                                var next = draftPatch
                                var map = next.features ?? [:]
                                if on == feature.enabled {
                                    map.removeValue(forKey: feature.id)
                                } else {
                                    map[feature.id] = on
                                }
                                next.features = map.isEmpty ? nil : map
                                commit(next)
                            }
                        )) {
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text(feature.title).lineLimit(1)
                                if let desc = feature.description, !desc.isEmpty {
                                    Text(desc).font(Theme.Font.label).foregroundStyle(.secondary)
                                }
                            }
                        }
                        .disabled(editDisabled)
                        .accessibilityIdentifier("integration-channel-feature-\(feature.id)")
                    }
                } header: {
                    SettingsHeading(String(localized: "Features"))
                }
            }
        }
        .onChange(of: base) { _, newBase in snapshot = ChannelSettingsSnapshot(settings: newBase) }
    }

    private struct ConversationChoice: Identifiable {
        var tag: String
        var title: String
        var id: String { tag }
    }

    private func conversationChoices(snapshot: ChannelSettingsSnapshot) -> [ConversationChoice] {
        let sameOwner = model.sameManager(editor.ref.manager.rawValue, model.assistantManagerID)
        let list = sameOwner ? model.assistantConversations : []
        var out = list.filter { $0.key != model.assistantMain }.prefix(15).map { session in
            ConversationChoice(
                tag: "c:\(session.machineID)/\(session.sessionID)",
                title: session.title.isEmpty ? String(localized: "New Chat [Quick Actions ea4b29]") : session.title
            )
        }
        if case .conversation(_, _, let title) = snapshot.savedTarget {
            let tag = snapshot.savedTarget.tag
            if !out.contains(where: { $0.tag == tag }) {
                out.insert(ConversationChoice(tag: tag, title: title?.isEmpty == false ? title! : String(localized: "A chat")), at: 0)
            }
        }
        return out
    }

    private func commit(_ next: ChannelRoutingEdit) {
        if next == ChannelRoutingEdit() {
            Task { await store.send(.discardDraft(editor.ref)) }
        } else {
            Task { await store.send(.edit(editor.ref, .channel(next))) }
        }
    }
}

// MARK: - Extension Full Configuration Editor

private struct ExtensionConfigEditorContent: View {
    @Environment(AppModel.self) private var model
    let store: IntegrationsStore
    let editor: IntegrationEditorState
    let base: IntegrationSettings

    @State private var formFields: [ExtensionField] = []
    @State private var rawScalarKeys: [String] = []
    @State private var pendingConfirm: PendingConfirmAction?
    @State private var launchers: [LauncherView]?
    @State private var loadingLaunchers = false
    /// The model lists the form's model and effort pickers read (#26266).
    @State private var catalogs = ExtensionModelCatalogs()

    private struct CatalogTaskID: Equatable {
        var manager: String?
        var refs: [ExtensionModelCatalogRef]
    }

    private struct PendingConfirmAction: Identifiable {
        var id: String
        var title: String
        var message: String
        var onConfirm: () -> Void
    }

    private var editDisabled: Bool {
        base.readOnly || editor.conflict != nil || editor.activity != .idle
    }

    private var activeConfig: [String: JSONValue] {
        if case .extensionConfiguration(let draft) = editor.draft { return draft }
        return base.configuration ?? [:]
    }

    private var scopedManagerID: String? {
        guard let raw = store.viewState.manager?.rawValue, !raw.isEmpty else { return nil }
        return raw
    }

    private var scopedMachines: [Machine] {
        AssistantSettingsRequestScope(
            group: model.hub?.group ?? "",
            manager: scopedManagerID,
            roster: model.managerRoster
        ).machines(model)
    }

    var body: some View {
        Group {
            if !formFields.isEmpty {
                Section {
                    ForEach(formFields) { field in
                        ExtensionConfigFieldSlice(
                            field: field,
                            path: [field.name],
                            config: activeConfig,
                            disabled: editDisabled,
                            machines: scopedMachines,
                            launchers: launchers,
                            loadingLaunchers: loadingLaunchers,
                            scopeFields: formFields,
                            catalogs: catalogs,
                            onUpdate: { path, value in
                                applyEdit(path: path, value: value)
                            },
                            onPickModel: { path, picked, scopeFields in
                                pickModel(picked, at: path, scopeFields: scopeFields)
                            },
                            onPickLauncher: { path, picked, scopeFields in
                                editLauncher(picked, at: path, scopeFields: scopeFields)
                            },
                            onConfirmAction: { id, title, message, action in
                                pendingConfirm = PendingConfirmAction(id: id, title: title, message: message, onConfirm: action)
                            }
                        )
                    }
                } header: {
                    SettingsHeading(String(localized: "Configuration [Integrations Editor]"))
                } footer: {
                    Text("Saving sends the complete configuration, preserving fields outside visible groups. [Integrations Editor]")
                }
            } else if !rawScalarKeys.isEmpty {
                Section {
                    ForEach(rawScalarKeys, id: \.self) { key in
                        RawConfigScalarRow(
                            key: key,
                            value: activeConfig[key],
                            disabled: editDisabled,
                            onChange: { newValue in
                                applyEdit(path: [key], value: newValue)
                            }
                        )
                    }
                } header: {
                    SettingsHeading(String(localized: "Configuration [Integrations Editor]"))
                } footer: {
                    Text("Saving sends the complete configuration, preserving all untouched keys. [Integrations Editor]")
                }
            } else {
                Section {
                    Text("No editable configuration fields were reported for this extension. [Integrations Editor]")
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                }
            }
        }
        .onAppear { refreshSchema(from: base) }
        .onChange(of: base) { _, newBase in refreshSchema(from: newBase) }
        .task(id: "\(base.ref.kind.rawValue):\(base.ref.id.rawValue):\(scopedManagerID ?? ""):\(IntegrationsPresentation.hasLauncherPickerField(formFields))") {
            await loadLaunchersIfNeeded()
        }
        .onChange(of: scopedManagerID) { catalogs.reset() }
        // Again when a launcher or computer changes, or the assistant (whose lists the reset dropped).
        .task(id: CatalogTaskID(manager: scopedManagerID, refs: ExtensionModelFields.referencedCatalogs(fields: formFields, config: activeConfig))) {
            guard let load = catalogLoader else { return }
            await catalogs.ensureAll(ExtensionModelFields.referencedCatalogs(fields: formFields, config: activeConfig), load: load)
        }
        .alert(
            pendingConfirm?.title ?? "",
            isPresented: Binding(
                get: { pendingConfirm != nil },
                set: { if !$0 { pendingConfirm = nil } }
            )
        ) {
            Button(String(localized: "Turn On")) {
                pendingConfirm?.onConfirm()
                pendingConfirm = nil
            }
            Button(String(localized: "Cancel"), role: .cancel) {
                pendingConfirm = nil
            }
        } message: {
            if let message = pendingConfirm?.message {
                Text(message)
            }
        }
    }

    private func loadLaunchersIfNeeded() async {
        guard launchers == nil, !loadingLaunchers,
              IntegrationsPresentation.hasLauncherPickerField(formFields),
              let api = model.hub?.api.manager(scopedManagerID) else { return }
        loadingLaunchers = true
        defer { loadingLaunchers = false }
        launchers = try? await api.allLaunchers()
    }

    private func refreshSchema(from settings: IntegrationSettings) {
        formFields = ExtensionConfigMerge.decodeFormFields(from: settings)
        let config = settings.configuration ?? [:]
        rawScalarKeys = config.keys.sorted().filter { key in
            switch config[key] {
            case .string, .bool, .number: true
            default: false
            }
        }
    }

    private func applyEdit(path: [String], value: JSONValue?) {
        commit(ExtensionConfigMerge.setting(activeConfig, at: path, to: value))
    }

    private func commit(_ updated: [String: JSONValue]) {
        if updated == (base.configuration ?? [:]) {
            Task { await store.send(.discardDraft(editor.ref)) }
        } else {
            Task { await store.send(.edit(editor.ref, .extensionConfiguration(updated))) }
        }
    }

    // MARK: Linked model and effort fields (#26266)

    private var catalogLoader: ExtensionModelCatalogs.Loader? {
        guard let api = model.hub?.api.manager(scopedManagerID) else { return nil }
        return { ref in try await ExtensionModel.readModelCatalog(api, ref) }
    }

    /// The settings as the store has them now (a pick that waited for a list must not edit an older copy).
    private var currentConfig: [String: JSONValue] {
        if let now = store.viewState.editor, now.ref == editor.ref, case .extensionConfiguration(let draft)? = now.draft { return draft }
        return store.viewState.editor?.base?.configuration ?? base.configuration ?? [:]
    }

    private static func scope(of path: [String], in config: [String: JSONValue]) -> [String: JSONValue] {
        path.count <= 1 ? config : ExtensionConfigMerge.value(in: config, at: Array(path.dropLast()))?.object ?? [:]
    }

    private static func setting(_ updates: [String: JSONValue?], in parent: [String], of config: [String: JSONValue]) -> [String: JSONValue] {
        updates.reduce(config) { out, update in ExtensionConfigMerge.setting(out, at: parent + [update.key], to: update.value) }
    }

    /// Picks a model; the effort fields that follow it lose a level it doesn't take.
    private func pickModel(_ picked: String?, at path: [String], scopeFields: [ExtensionField]) {
        guard let name = path.last, let field = scopeFields.first(where: { $0.name == name }) else { return }
        let config = activeConfig
        let row = Self.scope(of: path, in: config)
        let ref = ExtensionModelFields.catalogRef(model: field, in: row, fields: scopeFields)
        var updates: [String: JSONValue?] = [name: picked.map(JSONValue.string)]
        for clear in ExtensionModelFields.clearsAfterModelChange(fields: scopeFields, row: row, modelField: name, launcher: ref?.launcher ?? "",
                                                                 newModel: picked ?? "", catalog: catalogs.entry(ref)?.catalog) {
            updates.updateValue(nil, forKey: clear)
        }
        commit(Self.setting(updates, in: Array(path.dropLast()), of: config))
    }

    /// Every launcher edit, picked or typed (`ExtensionModelFields.launcherEdit`): the launcher now, and the models
    /// and efforts that follow it and no longer apply once its list is known, if the row still names it then.
    private func editLauncher(_ picked: String?, at path: [String], scopeFields: [ExtensionField]) {
        guard let name = path.last else { return }
        let parent = Array(path.dropLast())
        let config = activeConfig
        let edit = ExtensionModelFields.launcherEdit(picked, field: name, row: Self.scope(of: path, in: config), fields: scopeFields) {
            catalogs.entry($0)?.catalog
        }
        guard !edit.updates.isEmpty else { return }
        commit(Self.setting(edit.updates, in: parent, of: config))
        guard let ref = edit.pending, let load = catalogLoader else { return }
        Task {
            await catalogs.ensure(ref, load: load)
            let now = currentConfig
            let row = Self.scope(of: path, in: now)
            guard ExtensionModelFields.text(row, name) == ref.launcher, let catalog = catalogs.entry(ref)?.catalog else { return }
            let later = ExtensionModelFields.clearsAfterLauncherChange(fields: scopeFields, row: row, launcherField: name,
                                                                       newLauncher: ref.launcher, catalog: catalog)
            guard !later.isEmpty else { return }
            commit(Self.setting(Dictionary(uniqueKeysWithValues: later.map { ($0, JSONValue?.none) }), in: parent, of: now))
        }
    }
}

/// Renders one `ExtensionField` recursively while preserving all surrounding keys in the full config dictionary.
private struct ExtensionConfigFieldSlice: View {
    let field: ExtensionField
    let path: [String]
    let config: [String: JSONValue]
    let disabled: Bool
    let machines: [Machine]
    let launchers: [LauncherView]?
    let loadingLaunchers: Bool
    /// The fields of the object it sits in: its model, effort and launcher siblings (#26266).
    let scopeFields: [ExtensionField]
    let catalogs: ExtensionModelCatalogs
    let onUpdate: ([String], JSONValue?) -> Void
    let onPickModel: ([String], String?, [ExtensionField]) -> Void
    let onPickLauncher: ([String], String?, [ExtensionField]) -> Void
    let onConfirmAction: (String, String, String, @escaping () -> Void) -> Void

    private var scopeValues: [String: JSONValue] {
        path.count <= 1 ? config : ExtensionConfigMerge.value(in: config, at: Array(path.dropLast()))?.object ?? [:]
    }

    private var currentValue: JSONValue? {
        ExtensionConfigMerge.value(in: config, at: path)
    }

    private var fieldID: String {
        "integration-ext-field-\(path.joined(separator: "."))"
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            switch field.type {
            case "boolean":
                let currentBool = currentValue?.bool ?? field.default?.bool ?? false
                Toggle(isOn: Binding(
                    get: { currentBool },
                    set: { on in
                        if on, let confirm = field.confirm, !confirm.isEmpty {
                            onConfirmAction(path.joined(separator: "."), field.label, confirm) {
                                onUpdate(path, .bool(true))
                            }
                        } else {
                            onUpdate(path, .bool(on))
                        }
                    }
                )) {
                    Text(field.label).lineLimit(2)
                }
                .disabled(disabled)
                .accessibilityIdentifier(fieldID)

            case "integer", "number":
                ExtensionNumericFieldControl(
                    field: field,
                    value: currentValue,
                    disabled: disabled,
                    fieldID: fieldID,
                    onUpdate: { onUpdate(path, $0) }
                )

            case "object" where !(field.fields ?? []).isEmpty:
                Text(field.label)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(.secondary)
                    .padding(.top, Theme.Space.xs)
                ForEach(field.fields ?? []) { child in
                    ExtensionConfigFieldSlice(
                        field: child,
                        path: path + [child.name],
                        config: config,
                        disabled: disabled,
                        machines: machines,
                        launchers: launchers,
                        loadingLaunchers: loadingLaunchers,
                        scopeFields: field.fields ?? [],
                        catalogs: catalogs,
                        onUpdate: onUpdate,
                        onPickModel: onPickModel,
                        onPickLauncher: onPickLauncher,
                        onConfirmAction: onConfirmAction
                    )
                }

            case "array":
                arrayControl

            default:
                stringControl
            }

            if let description = field.description, !description.isEmpty {
                Text(description)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
    }

    @ViewBuilder private var arrayControl: some View {
        switch IntegrationsPresentation.arrayControlKind(field, value: currentValue) {
        case .machineSwitches:
            ExtensionMachineSwitchControl(
                field: field,
                value: currentValue,
                machines: machines,
                disabled: disabled,
                fieldID: fieldID,
                onUpdate: { onUpdate(path, $0) },
                onConfirmMachine: { machineID, machineName, confirm, action in
                    onConfirmAction("\(path.joined(separator: ".")).\(machineID)", machineName, confirm, action)
                }
            )

        case .enumMultiSelect:
            ExtensionEnumMultiSelectControl(
                field: field,
                choices: field.items?.enum ?? [],
                value: currentValue,
                disabled: disabled,
                fieldID: fieldID,
                onUpdate: { onUpdate(path, $0) }
            )

        case .stringList:
            ExtensionStringListControl(
                field: field,
                value: currentValue,
                disabled: disabled,
                fieldID: fieldID,
                onUpdate: { onUpdate(path, $0) }
            )

        case .preservedEntries:
            ExtensionPreservedEntryListRow(
                field: field,
                value: currentValue,
                fieldID: fieldID
            )
        }
    }

    @ViewBuilder private var stringControl: some View {
        if let choices = field.enum, !choices.isEmpty {
            Picker(selection: Binding(
                get: { currentValue?.string ?? "" },
                set: { raw in
                    if raw.isEmpty {
                        onUpdate(path, nil)
                    } else if let match = choices.first(where: { $0.id == raw }) {
                        onUpdate(path, match.value)
                    }
                }
            )) {
                Text("Not Set").tag("")
                ForEach(choices) { choice in
                    Text(choice.label).lineLimit(1).tag(choice.id)
                }
            } label: {
                Text(field.label).lineLimit(2)
            }
            .disabled(disabled)
            .accessibilityIdentifier(fieldID)
        } else if field.picksModel {
            let ref = ExtensionModelFields.catalogRef(model: field, in: scopeValues, fields: scopeFields)
            ExtensionModelPicker(
                title: field.label,
                value: currentValue?.string ?? "",
                launcher: ref?.launcher ?? "",
                entry: catalogs.entry(ref),
                launchers: launchers?.map(\.name),
                disabled: disabled,
                identifier: fieldID,
                onPick: { onPickModel(path, $0, scopeFields) }
            )
        } else if field.picksEffort {
            let ref = ExtensionModelFields.catalogRef(effort: field, in: scopeValues, fields: scopeFields)
            ExtensionEffortPicker(
                title: field.label,
                value: currentValue?.string ?? "",
                launcher: ref?.launcher ?? "",
                model: ExtensionModelFields.sibling(field.modelField, in: scopeValues, fields: scopeFields),
                entry: catalogs.entry(ref),
                disabled: disabled,
                identifier: fieldID,
                onPick: { onUpdate(path, $0.map(JSONValue.string)) }
            )
        } else if field.picksMachine {
            let pickerChoices = ExtensionPickerChoice.machines(
                field,
                current: currentValue?.string,
                machines: machines.map { ($0.id, $0.name, $0.os) }
            )
            ExtensionStringChoicePickerControl(
                label: field.label,
                choices: pickerChoices,
                value: currentValue?.string,
                disabled: disabled,
                fieldID: fieldID,
                onUpdate: { onUpdate(path, $0) }
            )
        } else if field.picksLauncher, let launchers {
            let pickerChoices = ExtensionPickerChoice.launchers(
                current: currentValue?.string,
                launchers: launchers
            )
            // Through the launcher edit, as a typed one: its followers clear what no longer applies (#26266).
            ExtensionStringChoicePickerControl(
                label: field.label,
                choices: pickerChoices,
                value: currentValue?.string,
                disabled: disabled,
                fieldID: fieldID,
                onUpdate: { onPickLauncher(path, $0?.string, scopeFields) }
            )
        } else {
            Text(field.label).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
            TextField(
                field.default?.string ?? field.label,
                text: Binding(
                    get: { currentValue?.string ?? "" },
                    set: { text in
                        // A launcher typed while the hub's launchers are not in edits as a picked one does.
                        if field.format == "launcher" {
                            onPickLauncher(path, text.isEmpty ? nil : text, scopeFields)
                        } else {
                            onUpdate(path, text.isEmpty ? nil : .string(text))
                        }
                    }
                )
            )
            .textInputAutocapitalization(.never)
            .autocorrectionDisabled()
            .keyboardType(field.format == "uri" ? .URL : field.format == "email" ? .emailAddress : .default)
            .disabled(disabled)
            .accessibilityIdentifier(fieldID)
            if field.picksLauncher, loadingLaunchers {
                Text("Loading launchers…")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
        }
    }
}

private struct ExtensionNumericFieldControl: View {
    let field: ExtensionField
    let value: JSONValue?
    let disabled: Bool
    let fieldID: String
    let onUpdate: (JSONValue?) -> Void

    @State private var text = ""
    @State private var invalid = false

    private var isInteger: Bool { field.type == "integer" }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(spacing: Theme.Space.s) {
                Text(field.label).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
                Spacer(minLength: Theme.Space.s)
                if isInteger {
                    let currentDouble = value?.double ?? value?.int.map(Double.init)
                    Stepper("") {
                        let next = Int(ExtensionIntegerStepper.next(field, current: currentDouble, up: true))
                        text = "\(next)"
                        invalid = false
                        onUpdate(.number(Double(next)))
                    } onDecrement: {
                        let next = Int(ExtensionIntegerStepper.next(field, current: currentDouble, up: false))
                        text = "\(next)"
                        invalid = false
                        onUpdate(.number(Double(next)))
                    }
                    .labelsHidden()
                    .disabled(disabled)
                }
            }
            TextField(
                field.label,
                text: Binding(
                    get: { text },
                    set: { raw in
                        text = raw
                        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
                        if trimmed.isEmpty {
                            invalid = false
                            onUpdate(nil)
                        } else if isInteger {
                            if let parsed = Int(trimmed) {
                                invalid = false
                                onUpdate(.number(Double(parsed)))
                            } else {
                                invalid = true
                            }
                        } else if let parsed = Double(trimmed), parsed.isFinite {
                            invalid = false
                            onUpdate(.number(parsed))
                        } else {
                            invalid = true
                        }
                    }
                )
            )
            .keyboardType(isInteger ? .numberPad : .decimalPad)
            .font(Theme.Font.code)
            .disabled(disabled)
            .accessibilityIdentifier(fieldID)

            if invalid {
                Text("Enter a valid number. [Integrations Editor]")
                    .font(Theme.Font.label)
                    .foregroundStyle(Theme.danger)
            }
        }
        .onAppear(perform: syncFromValue)
        .onChange(of: value) { syncFromValue() }
    }

    private func syncFromValue() {
        switch value {
        case .number(let d):
            if isInteger || d.rounded(.towardZero) == d {
                text = "\(Int(d))"
            } else {
                text = "\(d)"
            }
            invalid = false
        case nil, .null: text = ""; invalid = false
        default: break
        }
    }
}

private struct ExtensionPreservedEntryListRow: View {
    let field: ExtensionField
    let value: JSONValue?
    let fieldID: String

    private var entryCount: Int {
        value?.array?.count ?? 0
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            LabeledContent(field.label) {
                Text(verbatim: "\(entryCount)")
                    .font(Theme.Font.body.monospacedDigit())
                    .foregroundStyle(.secondary)
            }
            Text("Structured entries and their secrets are preserved as saved. Manage individual entries in the extension's own settings. [Integrations Editor]")
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
        }
        .accessibilityIdentifier(fieldID)
    }
}

private struct ExtensionMachineSwitchControl: View {
    let field: ExtensionField
    let value: JSONValue?
    let machines: [Machine]
    let disabled: Bool
    let fieldID: String
    let onUpdate: (JSONValue?) -> Void
    let onConfirmMachine: (String, String, String, @escaping () -> Void) -> Void

    private var selectedIDs: [String] {
        (value?.array ?? field.default?.array ?? []).compactMap(\.string)
    }

    private var filteredMachines: [Machine] {
        let os = field.items?.os ?? []
        return machines.filter { os.isEmpty || os.contains($0.os ?? "") }
    }

    private var unknownIDs: [String] {
        selectedIDs.filter { id in !filteredMachines.contains { $0.id == id } }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Text(field.label)
                .font(Theme.Font.labelStrong)
                .foregroundStyle(.secondary)
                .lineLimit(2)
                .accessibilityIdentifier(fieldID)
            if filteredMachines.isEmpty && unknownIDs.isEmpty {
                Text(field.items?.os == ["darwin"]
                     ? String(localized: "This hub doesn't have a Mac yet.")
                     : String(localized: "This hub doesn't have any machines yet."))
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .accessibilityIdentifier(fieldID)
            }
            ForEach(filteredMachines) { machine in
                machineToggle(id: machine.id, name: machine.name.isEmpty ? machine.id : machine.name, subtitle: nil)
            }
            ForEach(unknownIDs, id: \.self) { id in
                machineToggle(id: id, name: id, subtitle: String(localized: "Can't find this machine"))
            }
        }
    }

    private func machineToggle(id: String, name: String, subtitle: String?) -> some View {
        Toggle(isOn: Binding(
            get: { selectedIDs.contains(id) },
            set: { on in
                if on, let confirm = field.confirm, !confirm.isEmpty {
                    onConfirmMachine(id, name, confirm) {
                        var next = selectedIDs.filter { $0 != id }
                        next.append(id)
                        onUpdate(.array(next.map(JSONValue.string)))
                    }
                } else {
                    var next = selectedIDs.filter { $0 != id }
                    if on { next.append(id) }
                    onUpdate(next.isEmpty ? nil : .array(next.map(JSONValue.string)))
                }
            }
        )) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(name).lineLimit(1)
                if let subtitle, !subtitle.isEmpty {
                    Text(subtitle)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
            }
        }
        .disabled(disabled)
        .accessibilityIdentifier("\(fieldID)-\(id)")
    }
}

private struct ExtensionEnumMultiSelectControl: View {
    let field: ExtensionField
    let choices: [ExtensionFormChoice]
    let value: JSONValue?
    let disabled: Bool
    let fieldID: String
    let onUpdate: (JSONValue?) -> Void

    private var selected: [String] {
        (value?.array ?? field.default?.array ?? []).compactMap(\.string)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Text(field.label)
                .font(Theme.Font.labelStrong)
                .foregroundStyle(.secondary)
                .lineLimit(2)
                .accessibilityIdentifier(fieldID)
            ForEach(choices) { choice in
                let raw = choice.value.string ?? choice.id
                Toggle(isOn: Binding(
                    get: { selected.contains(raw) },
                    set: { on in
                        var next = selected.filter { $0 != raw }
                        if on { next.append(raw) }
                        onUpdate(next.isEmpty ? nil : .array(next.map(JSONValue.string)))
                    }
                )) {
                    Text(choice.label).lineLimit(1)
                }
                .disabled(disabled)
                .accessibilityIdentifier("\(fieldID)-\(raw)")
            }
        }
    }
}

private struct ExtensionStringChoicePickerControl: View {
    let label: String
    let choices: [ExtensionPickerChoice]
    let value: String?
    let disabled: Bool
    let fieldID: String
    let onUpdate: (JSONValue?) -> Void

    var body: some View {
        Picker(selection: Binding(
            get: { value ?? "" },
            set: { raw in onUpdate(raw.isEmpty ? nil : .string(raw)) }
        )) {
            Text("Not Set").tag("")
            ForEach(choices) { choice in
                Text(choice.label).lineLimit(1).tag(choice.value)
            }
        } label: {
            Text(label).lineLimit(2)
        }
        .disabled(disabled)
        .accessibilityIdentifier(fieldID)
    }
}

private struct ExtensionStringListControl: View {
    let field: ExtensionField
    let value: JSONValue?
    let disabled: Bool
    let fieldID: String
    let onUpdate: (JSONValue?) -> Void

    @State private var draftItem = ""

    private var items: [String] {
        (value?.array ?? []).compactMap(\.string)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(field.label).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
            ForEach(items, id: \.self) { entry in
                HStack(spacing: Theme.Space.s) {
                    Text(entry).font(Theme.Font.body).lineLimit(1)
                    Spacer(minLength: Theme.Space.s)
                    if !disabled {
                        Button {
                            let next = items.filter { $0 != entry }
                            onUpdate(next.isEmpty ? nil : .array(next.map(JSONValue.string)))
                        } label: {
                            ThemedIcon(Theme.Icon.clear).foregroundStyle(.secondary)
                        }
                        .buttonStyle(.borderless)
                        .accessibilityLabel(String(localized: "Remove \(entry) [Integrations Editor]"))
                    }
                }
            }
            if !disabled {
                HStack(spacing: Theme.Space.s) {
                    TextField(String(localized: "Add item… [Integrations Editor]"), text: $draftItem)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .accessibilityIdentifier(fieldID)
                    Button {
                        let trimmed = draftItem.trimmingCharacters(in: .whitespacesAndNewlines)
                        guard !trimmed.isEmpty else { return }
                        var next = items
                        if !next.contains(trimmed) { next.append(trimmed) }
                        draftItem = ""
                        onUpdate(.array(next.map(JSONValue.string)))
                    } label: {
                        Text("Add").lineLimit(1)
                    }
                    .disabled(draftItem.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
            }
        }
    }
}

private struct RawConfigScalarRow: View {
    let key: String
    let value: JSONValue?
    let disabled: Bool
    let onChange: (JSONValue?) -> Void

    var body: some View {
        switch value {
        case .bool(let flag):
            Toggle(isOn: Binding(get: { flag }, set: { onChange(.bool($0)) })) {
                Text(key).font(Theme.Font.code).lineLimit(1)
            }
            .disabled(disabled)
            .accessibilityIdentifier("integration-raw-field-\(key)")
        case .string(let text):
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(key).font(Theme.Font.code).foregroundStyle(.secondary)
                TextField(key, text: Binding(get: { text }, set: { onChange(.string($0)) }))
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                    .disabled(disabled)
                    .accessibilityIdentifier("integration-raw-field-\(key)")
            }
        case .number(let num):
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(key).font(Theme.Font.code).foregroundStyle(.secondary)
                let formatted = num.rounded(.towardZero) == num ? "\(Int(num))" : "\(num)"
                TextField(key, text: Binding(
                    get: { formatted },
                    set: { raw in if let parsed = Double(raw), parsed.isFinite { onChange(.number(parsed)) } }
                ))
                .keyboardType(.decimalPad)
                .font(Theme.Font.code)
                .disabled(disabled)
                .accessibilityIdentifier("integration-raw-field-\(key)")
            }
        default:
            EmptyView()
        }
    }
}
#endif
