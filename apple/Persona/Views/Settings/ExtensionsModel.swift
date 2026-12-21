import Foundation
import Observation
import PersonaWire

// Settings › Extensions (docs/extensions/extensions.md「The hub's API」): the hub's plugins, each one's switch, its configuration as a form drawn
// from its schema (`form.fields`), its secrets, write-only, and the pages it draws (`ui`, ExtensionUIModel). Installing,
// upgrading and removing are done on the hub's machine (`personad plugin`), or from a plugin market the hub has
// (ExtensionMarketModel: only what a market lists).

/// One of GET /api/v1/plugins.
nonisolated struct HubExtension: Codable, Hashable, Sendable, Identifiable {
    var id: String
    var name: String
    var kind: String
    /// disabled | needs_setup | incompatible | stopped | starting | running | error (an older hub: starting | running |
    /// error | disabled).
    var status: String
    var error: String?
    var version: String?
    /// builtin | hub.json | installed (nil: a hub from before the plugin base).
    var source: String?
    var enabled: Bool?
    var description: String?
    /// Declared client platforms this extension's UI supports; omitted means all platforms.
    var clients: [String]? = nil
    /// The extension points it contributes to, with the ids.
    var contributes: [String: [String]]?
    /// What it still needs before it runs, in words.
    var needsSetup: [String]?
    var warnings: [String]?
    /// A plugin from a market (a hub with plugin_auto_upgrade): its own auto-upgrade switch, its newer version and what
    /// happened last with an upgrade (docs/extensions/extensions.md「Auto-upgrade」).
    var autoUpgrade: Bool?
    /// Why its own switch does not apply now: "market_removed" once its market is gone, or "disabled" while it is off.
    var autoUpgradePaused: String?
    var marketWasRemoved: Bool { autoUpgradePaused == "market_removed" }
    /// The market it upgrades from, retained after that market is removed (nil: a hub from before this field).
    var market: String?
    var upgrade: ExtensionUpgrade?
    var upgradeNote: ExtensionUpgradeNote?
    /// An extension with a program on computers: how that program is on each machine it is switched on for.
    var nodes: [ExtensionNodeState]?
    /// How that program is across all its machines, aggregated by the hub; the status follows it while the hub's own
    /// process is idle, so a node-only extension does not say "stopped" while it runs on every machine.
    var nodeStatus: NodeStatusSummary?
    /// Its sign-in (a hub with extension_auth, #4507): the hub's last word on it.
    var auth: ExtensionAuth?
    /// The command-line programs this version runs with.
    var tools: [ExtensionToolUse]?
    /// Whose it is (docs/protocol/protocol.md "Per-manager routing"): the hub stamps every item of its merged list, and
    /// every manager lists its own built-ins, so one id can be there once per manager. nil: a hub from before managers.
    var manager: String?
    var attached: ExtensionAttached?
    var sandbox: ExtensionSandbox?
    /// Optional catalog artwork/popularity on newer hubs; absent on legacy responses.
    var iconURL: String?
    var downloads: Int?
    var downloadsUpdatedAt: Date?

    enum CodingKeys: String, CodingKey {
        case id, name, kind, status, error, version, source, enabled, description, clients, contributes, warnings, market, upgrade, nodes, auth, tools, manager, attached, sandbox, downloads
        case iconURL = "icon_url", downloadsUpdatedAt = "downloads_updated_at", nodeStatus = "node_status"
        case needsSetup = "needs_setup", autoUpgrade = "auto_upgrade", autoUpgradePaused = "auto_upgrade_paused", upgradeNote = "upgrade_note"
    }

    /// Its identity in a merged list: the id and the manager (the same built-in is listed under each).
    var listKey: String { manager.map { "\($0)/\(id)" } ?? id }
}

/// An independently running extension connected to the manager's sockets.
nonisolated struct ExtensionAttached: Codable, Hashable, Sendable {
    var online: Bool
    var since: Date?
    var error: String?
    var version: String?
}

/// The manager's sandbox state; egress preserves its counters without assuming their schema.
nonisolated struct ExtensionSandbox: Codable, Hashable, Sendable {
    var enabled: Bool
    var `default`: Bool
    var chosen: Bool
    var active: Bool
    var why: String?
    var detail: String?
    var trusted: Bool?
    var egress: [String: JSONValue]
}

/// The hub's aggregate of an extension's node program across its machines (Go ExtensionNodeStatusView).
nonisolated struct NodeStatusSummary: Codable, Hashable, Sendable {
    var total: Int
    var running: Int
    var starting: Int
    var stopped: Int
    var offline: Int
    var abnormal: Int
}

/// An extension's program on one machine (docs/extensions/extensions.md「Programs running on computers」).
nonisolated struct ExtensionNodeState: Codable, Hashable, Sendable {
    var machineID: String
    var version: String?
    /// running | starting | stopped | error | missing | lease_expired | offline | outdated
    var state: String
    var error: String?

    enum CodingKeys: String, CodingKey {
        case version, state, error
        case machineID = "machine_id"
    }

    /// How it is, for the machine's row: what the user can make of it (nil: switched on, nothing heard yet).
    static func status(_ s: ExtensionNodeState?) -> String {
        guard let s else { return String(localized: "Waiting for the hub to send the program") }
        let error = s.error.map(exitText)
        switch s.state {
        case "running": return s.version.map { String(localized: "Running · \($0)") } ?? String(localized: "Running [Extensions Model 1f1cd2]")
        case "starting": return String(localized: "Starting [Extensions Model 0abbfb]")
        case "missing": return String(localized: "Sending the program")
        case "offline": return String(localized: "Offline: starts once connected")
        case "lease_expired": return String(localized: "Disconnected from the hub too long; stopped, and starts again once connected")
        case "outdated": return String(localized: "personad on this computer is too old; update it to run")
        case "error": return error.map { String(localized: "Program error: \($0)") } ?? String(localized: "Program error")
        default: return error.map { String(localized: "\(s.state): \($0)", comment: "A program state the app does not know, and its error") } ?? s.state
        }
    }

    /// Go's words for how a program ended (exec.ExitError), in the apps' words: exit status 3 → Exit code 3.
    static func exitText(_ error: String) -> String {
        error.replacing(#/\bexit status (-?\d+)/#) { m in let code = String(m.1); return String(localized: "Exit code \(code)") }
            .replacing(#/\bsignal: ([a-z ]+)/#) { m in let signal = String(m.1); return String(localized: "ended by signal (\(signal))") }
    }
}

/// A market plugin's newer version and where it stands (ExtensionView.upgrade, GET /api/v1/plugins/-/upgrades).
nonisolated struct ExtensionUpgrade: Codable, Hashable, Sendable, Identifiable {
    var id: String
    var name: String?
    var market: String
    var from: String
    var to: String
    /// available | waiting_idle | needs_permission | off | skipped | failed | incompatible
    var state: String
    var addedPermissions: [ExtensionPermission]?
    var detail: String?
    /// "user" when a skipped version is one the user rolled back from (nil: it didn't start).
    var skippedBy: String?
    /// The new version's ID when it changes the extension's ID (`id` stays the installed one).
    var renameTo: String?
    /// The market it was installed from, when that market no longer lists it and `market` (the official one) does:
    /// the move waits for the owner's confirmation (#36381).
    var movedFrom: String?

    enum CodingKeys: String, CodingKey {
        case id, name, market, from, to, state, detail
        case addedPermissions = "added_permissions"
        case skippedBy = "skipped_by"
        case renameTo = "rename_to"
        case movedFrom = "moved_from"
    }
}

/// What happened last with a plugin's upgrade.
nonisolated struct ExtensionUpgradeNote: Codable, Hashable, Sendable {
    /// upgraded | rolled_back | needs_permission | failed
    var kind: String
    var from: String
    var to: String
    var detail: String?
    var at: Date
}

/// GET /api/v1/plugins/-/upgrades: the global switch and the newer versions.
nonisolated struct ExtensionUpgrades: Decodable, Hashable, Sendable {
    var auto: Bool
    var upgrades: [ExtensionUpgrade]
}

/// One field of a plugin's configuration form (`form.fields`): the hub's reading of the manifest's JSON Schema subset.
nonisolated struct ExtensionField: Codable, Hashable, Sendable, Identifiable {
    var name: String
    /// string | integer | number | boolean | array | object
    var type: String
    var title: String?
    var description: String?
    var `default`: JSONValue?
    var required: Bool?
    var `enum`: [ExtensionFormChoice]?
    var format: String?
    var pattern: String?
    var minLength: Int?
    var maxLength: Int?
    var minimum: Double?
    var maximum: Double?
    /// How far an integer stepper moves; typing and validation are independent of this hint.
    var step: Int?
    /// An array's items (strings, maybe from a list of choices, or a flat entry object).
    var items: ExtensionItems?
    var minItems: Int?
    var maxItems: Int?
    var uniqueItems: Bool?
    /// An object's fields (a group of the form).
    var fields: [ExtensionField]?
    /// x-secret: one write-only secret owned by each entry of an entry list (#9504).
    var secret: ExtensionEntrySecret?
    /// True on an entry address field whose change clears that entry's secret on save.
    var clearsSecret: Bool?
    /// What to ask before a switch of it is turned on (x-confirm; the plugin cua's 「扩展开着时不自动锁屏」).
    var confirm: String?
    /// format machine: only machines of these systems (x-os); nil, any.
    var os: [String]?
    /// format model: the sibling field (format launcher) whose launcher's models it lists (x-launcher-field, #26266).
    var launcherField: String?
    /// format model: the optional sibling field (format machine) whose computer's list it reads (x-machine-field).
    var machineField: String?
    /// format effort: the sibling field (format model) whose model's thinking efforts it lists (x-model-field).
    var modelField: String?

    var id: String { name }
    var label: String { title?.isEmpty == false ? title! : name }
    /// One of the hub's machines by id (format machine on a string): a picker of them (#2385).
    var picksMachine: Bool { type == "string" && format == "machine" && (self.enum ?? []).isEmpty }
    /// One of the hub's launchers by name (format launcher): a picker of them (#2385).
    var picksLauncher: Bool { type == "string" && format == "launcher" && (self.enum ?? []).isEmpty }
    /// A top-level list of flat entries, each owning its own write-only secret (#9504).
    var isEntryList: Bool { type == "array" && items?.type == "object" && secret != nil && !(items?.fields ?? []).isEmpty }
    /// A top-level list of flat rows with no secret (a plain object list, #26266): a card per row, edited in the form.
    var isObjectList: Bool { type == "array" && items?.type == "object" && secret == nil && !(items?.fields ?? []).isEmpty }
    /// One of its launcher sibling's models (format model, #26266): a picker of them; without the sibling, typed.
    var picksModel: Bool { type == "string" && format == "model" && (self.enum ?? []).isEmpty && launcherField?.isEmpty == false }
    /// One of its model sibling's thinking efforts (format effort, #26266): a picker of them; without the sibling, typed.
    var picksEffort: Bool { type == "string" && format == "effort" && (self.enum ?? []).isEmpty && modelField?.isEmpty == false }

    enum CodingKeys: String, CodingKey {
        case name, type, title, description, `default`, required, `enum`, format, pattern, minimum, maximum, step, items, fields, secret, confirm, os
        case minLength = "min_length", maxLength = "max_length", minItems = "min_items", maxItems = "max_items"
        case uniqueItems = "unique_items", clearsSecret = "clears_secret"
        case launcherField = "launcher_field", machineField = "machine_field", modelField = "model_field"
    }
}

/// x-secret: one write-only secret owned by each entry of an entry list (#9504).
nonisolated struct ExtensionEntrySecret: Codable, Hashable, Sendable {
    var name: String
    var title: String
    var description: String?
    var required: Bool?
    var hint: String?
}

/// Integer configuration steppers share the Android app's fallback and bounds rules.
nonisolated enum ExtensionIntegerStepper {
    static func next(_ field: ExtensionField, current: Double?, up: Bool) -> Double {
        let from = current?.rounded(.towardZero) ?? field.default?.double?.rounded(.towardZero)
            ?? field.minimum?.rounded(.up) ?? 0
        let step = Double(field.step ?? 1)
        var next = from + (up ? step : -step)
        if let minimum = field.minimum { next = max(next, minimum.rounded(.up)) }
        if let maximum = field.maximum { next = min(next, maximum.rounded(.down)) }
        return next
    }

    static func canStep(_ field: ExtensionField, current: Double?, up: Bool) -> Bool {
        guard let current else { return true }
        return up ? field.maximum.map { current < $0 } ?? true : field.minimum.map { current > $0 } ?? true
    }
}

/// One choice of a machine or launcher picker (#2385). `missing`: the value names none of them; it is kept, first, so it
/// shows and can be changed.
nonisolated struct ExtensionPickerChoice: Hashable, Sendable, Identifiable {
    var value: String
    var label: String
    var missing = false
    var id: String { value }

    /// The machines of the systems the field names (x-os), by name.
    static func machines(_ field: ExtensionField, current: String?, machines: [(id: String, name: String, os: String?)]) -> [Self] {
        let os = field.os ?? []
        let out = machines.filter { os.isEmpty || os.contains($0.os ?? "") }
            .map { Self(value: $0.id, label: $0.name.isEmpty ? $0.id : $0.name) }
        return keeping(current, in: out, missing: { String(localized: "\($0) (no such machine)") })
    }

    /// The launchers that are shown (not hidden), by their name, with the one they are started by beside a display
    /// name that differs.
    static func launchers(current: String?, launchers: [LauncherView]) -> [Self] {
        let out = launchers.filter { $0.hidden != true }
            .map { Self(value: $0.name, label: $0.title == $0.name ? $0.name : "\($0.title) (\($0.name))") }
        return keeping(current, in: out, missing: { String(localized: "\($0) (no such launcher)") })
    }

    private static func keeping(_ current: String?, in list: [Self], missing: (String) -> String) -> [Self] {
        guard let current, !current.isEmpty, !list.contains(where: { $0.value == current }) else { return list }
        return [Self(value: current, label: missing(current), missing: true)] + list
    }
}

/// An array field's items.
nonisolated struct ExtensionItems: Codable, Hashable, Sendable {
    var type: String
    var `enum`: [ExtensionFormChoice]?
    /// machine: the hub's machines by id, drawn as a switch each (`ExtensionMachineSwitches`).
    var format: String?
    /// For machine: only machines of these systems (darwin, linux, windows); nil, any.
    var os: [String]?
    /// For an entry list (`type == "object"`): one entry's declared flat string fields.
    var fields: [ExtensionField]?
}

/// One value of a field's choices, with its label.
nonisolated struct ExtensionFormChoice: Codable, Hashable, Sendable, Identifiable {
    var value: JSONValue
    var title: String?
    var id: String { value.string ?? "\(value)" }
    var label: String { title?.isEmpty == false ? title! : (value.string ?? "") }
}

/// A declared secret and whether it has a value (never the value).
nonisolated struct ExtensionSecret: Codable, Hashable, Sendable, Identifiable {
    var name: String
    var title: String
    var description: String?
    var required: Bool?
    var set: Bool
    /// The value's last four characters, only when it is set and the extension asked for them (#5906): to tell which
    /// key it is without showing it.
    var hint: String?
    /// It holds a provider's reference, not a value (docs/extensions/secret-providers.md).
    var reference: SecretReference?
    /// When non-empty, `name` is a live entry's host-minted storage ID in this entry list (#9504).
    var list: String?
    /// Display title of the live entry when `list` is set.
    var entryTitle: String?
    var id: String { name }
    /// Whether this secret belongs to an entry in an entry list rather than the fixed Secrets group.
    var isEntrySecret: Bool { list?.isEmpty == false }

    private enum CodingKeys: String, CodingKey {
        case name, title, description, required, set, hint, reference, list
        case entryTitle = "entry_title"
    }
}

/// A setting that holds one of a provider's references: another extension's secret, or a model provider's key (on one
/// computer when `machine` is set).
nonisolated struct ExtensionSecretUser: Codable, Hashable, Sendable, Identifiable {
    var kind: String
    var `extension`: String?
    var extensionName: String?
    var secret: String?
    var secretTitle: String?
    /// A live entry's display title when `secret` is its host-owned storage ID (#9504).
    var entryTitle: String?
    var launcher: String?
    var launcherName: String?
    var machine: String?
    var reference: String
    var id: String { [kind, `extension` ?? launcher ?? "", secret ?? machine ?? ""].joined(separator: "/") }
    private enum CodingKeys: String, CodingKey {
        case kind, `extension`, secret, launcher, machine, reference
        case extensionName = "extension_name", secretTitle = "secret_title", entryTitle = "entry_title", launcherName = "launcher_name"
    }
}

/// An "Always" of a hand-off card: this reference for this launcher on this computer, asked no more in the user's own
/// conversations.
nonisolated struct HandoffRule: Codable, Hashable, Sendable, Identifiable {
    var id: String
    var reference: String
    var launcher: String
    var machine: String
    var by: String?
    var at: String?
}

/// A line of what a plugin may do (`permissions`).
nonisolated struct ExtensionPermission: Codable, Hashable, Sendable, Identifiable {
    var key: String
    var title: String
    var detail: String?
    var id: String { key }
}

/// An installed, enabled pack member that switching the pack off would switch off too.
nonisolated struct ExtensionPackEnabledMember: Decodable, Hashable, Sendable {
    var id: String
    var name: String?

    var displayName: String {
        if let name, !name.isEmpty { return name }
        return id
    }
}

/// GET /api/v1/plugins/{id}/-/: the plugin with its form, settings, secrets and permissions.
nonisolated struct HubExtensionDetail: Decodable, Hashable, Sendable {
    var plugin: HubExtension
    var publisher: String?
    var homepage: String?
    var origin: String?
    var previousVersion: String?
    /// hub.json's: switched and set up there only.
    var readOnly: Bool
    var form: [ExtensionField]
    var config: [String: JSONValue]
    var secrets: [ExtensionSecret]
    var permissions: [ExtensionPermission]
    /// The pages it draws (placement plugin_page), a row each.
    var ui: [ExtensionUIPlace]
    /// The field (format machine) that picks the computers its program runs on; their rows say how it is there.
    var nodeMachines: String?
    var contributions: [ExtensionContributionSwitch]?
    /// The extension's declared scheduled jobs with server words and state (#13402, `ExtensionScheduleView`): one row
    /// per job of the full manifest, including switched-off ones; omitted when the extension has no jobs or the hub
    /// is older, so the Automatic runs section stays hidden.
    var schedules: [ExtensionScheduleView]?
    var depends: [ExtensionDependencyStatus]?
    var extensionPack: [ExtensionPackMember]?
    /// New hubs switch installed members with the pack; absent means an older hub switches only the pack.
    var packMembersFollow: Bool?
    var packOn: [ExtensionPackEnabledMember]?
    var packOff: [String]?
    /// A secret provider's: the settings that hold its references, and its Always rules for hand-offs.
    var secretUsers: [ExtensionSecretUser]
    var handoffRules: [HandoffRule]

    private struct Form: Decodable { var fields: [ExtensionField]? }
    private enum CodingKeys: String, CodingKey {
        case publisher, homepage, origin, form, config, secrets, permissions, ui, contributions, schedules, depends
        case extensionPack = "extension_pack", packMembersFollow = "pack_members_follow", packOn = "pack_on", packOff = "pack_off"
        case secretUsers = "secret_users", handoffRules = "handoff_rules"
        case previousVersion = "previous_version", readOnly = "read_only", nodeMachines = "node_machines"
    }

    init(from decoder: Decoder) throws {
        plugin = try HubExtension(from: decoder)
        let c = try decoder.container(keyedBy: CodingKeys.self)
        publisher = try c.decodeIfPresent(String.self, forKey: .publisher)
        homepage = try c.decodeIfPresent(String.self, forKey: .homepage)
        origin = try c.decodeIfPresent(String.self, forKey: .origin)
        previousVersion = try c.decodeIfPresent(String.self, forKey: .previousVersion)
        readOnly = try c.decodeIfPresent(Bool.self, forKey: .readOnly) ?? false
        form = try c.decodeIfPresent(Form.self, forKey: .form)?.fields ?? []
        config = try c.decodeIfPresent([String: JSONValue].self, forKey: .config) ?? [:]
        secrets = try c.decodeIfPresent([ExtensionSecret].self, forKey: .secrets) ?? []
        permissions = try c.decodeIfPresent([ExtensionPermission].self, forKey: .permissions) ?? []
        ui = (try c.decodeIfPresent([ExtensionUIPlace].self, forKey: .ui) ?? []).filter(\.isExtensionPage)
        nodeMachines = try c.decodeIfPresent(String.self, forKey: .nodeMachines)
        contributions = try c.decodeIfPresent([ExtensionContributionSwitch].self, forKey: .contributions)
        schedules = try c.decodeIfPresent([ExtensionScheduleView].self, forKey: .schedules)
        depends = try c.decodeIfPresent([ExtensionDependencyStatus].self, forKey: .depends)
        extensionPack = try c.decodeIfPresent([ExtensionPackMember].self, forKey: .extensionPack)
        packMembersFollow = try c.decodeIfPresent(Bool.self, forKey: .packMembersFollow)
        packOn = try c.decodeIfPresent([ExtensionPackEnabledMember].self, forKey: .packOn)
        packOff = try c.decodeIfPresent([String].self, forKey: .packOff)
        secretUsers = try c.decodeIfPresent([ExtensionSecretUser].self, forKey: .secretUsers) ?? []
        handoffRules = try c.decodeIfPresent([HandoffRule].self, forKey: .handoffRules) ?? []
    }
}

/// GET /api/v1/plugins: the plugins, and whether this hub has plugin markets (`markets`: Settings › Extensions › Extension Market).
nonisolated struct HubExtensionList: Decodable, Sendable {
    var plugins: [HubExtension]
    var canInstall: Bool
    var markets: Bool

    private enum CodingKeys: String, CodingKey {
        case plugins, extensions, markets
        case canInstall = "can_install"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        // `extensions` under /api/v1/extensions, `plugins` under the old path (#1844).
        plugins = try c.decodeIfPresent([HubExtension].self, forKey: .extensions)
            ?? c.decodeIfPresent([HubExtension].self, forKey: .plugins) ?? []
        canInstall = try c.decodeIfPresent(Bool.self, forKey: .canInstall) ?? false
        markets = try c.decodeIfPresent(Bool.self, forKey: .markets) ?? false
    }
}

extension APIClient {
    /// Every detail-returning extension settings request opts into entry lists and plain object lists (#26266) so
    /// responses never hide their editors.
    static let entryListsQuery = ["entry_lists": "1", "object_lists": "1"]
    /// Immediate fixed-field writes preserve the hub's current entry lists and object lists while still returning the
    /// opted-in detail.
    static let preserveEntriesQuery = ["entry_lists": "1", "object_lists": "1", "preserve_entries": "1"]

    func plugins() async throws -> [HubExtension] { try await pluginList().plugins }

    func pluginList() async throws -> HubExtensionList { try await get(extensionPath("")) }

    /// Detail responses include the same filtered pages as the catalog, including
    /// after a settings change. Keep their renderer negotiation in step.
    func extensionDetail(_ method: String, _ path: String, query: [String: String] = Self.entryListsQuery,
                         body: (any Encodable)? = nil, timeout: TimeInterval = 30) async throws -> HubExtensionDetail {
        let data = try await request(method, path, query: query, body: body, timeout: timeout,
                                     extraHeaders: extensionUIHeaders)
        return try JSON.decoder.decode(HubExtensionDetail.self, from: data)
    }

    func plugin(_ id: String) async throws -> HubExtensionDetail {
        try await extensionDetail("GET", extensionPath("/\(id)/-/"))
    }

    func setExtension(_ id: String, autoUpgrade: Bool) async throws -> HubExtensionDetail {
        try await extensionDetail("PUT", extensionPath("/\(id)/-/auto-upgrade"), body: ["auto": autoUpgrade])
    }

    func pluginUpgrades() async throws -> ExtensionUpgrades { try await get(extensionPath("/-/upgrades")) }

    func setExtensionUpgrades(auto: Bool) async throws -> ExtensionUpgrades {
        try JSON.decoder.decode(ExtensionUpgrades.self, from: try await request("PUT", extensionPath("/-/upgrades"), body: ["auto": auto]))
    }

    func setExtension(_ id: String, enabled: Bool, cascade: Bool = false) async throws -> HubExtensionDetail {
        var body = ["enabled": enabled]
        if cascade { body["cascade"] = true }
        return try await extensionDetail("PUT", extensionPath("/\(id)/-/enabled"), body: body)
    }

    func setExtension(_ id: String, config: [String: JSONValue], preserveEntries: Bool = false) async throws -> HubExtensionDetail {
        struct Body: Encodable { var config: [String: JSONValue] }
        let query = preserveEntries ? Self.preserveEntriesQuery : Self.entryListsQuery
        return try await extensionDetail("PUT", extensionPath("/\(id)/-/config"), query: query, body: Body(config: config))
    }

    func setExtension(_ id: String, secret name: String, value: String) async throws -> HubExtensionDetail {
        try await extensionDetail("PUT", extensionPath("/\(id)/-/secrets/\(name)"), body: ["value": value])
    }

    func setExtension(_ id: String, secret name: String, reference: String) async throws -> HubExtensionDetail {
        try await extensionDetail("PUT", extensionPath("/\(id)/-/secrets/\(name)"), body: ["reference": reference])
    }

    func removeHandoffRule(_ id: String, rule: String) async throws -> HubExtensionDetail {
        try await extensionDetail("DELETE", extensionPath("/\(id)/-/handoff-rules/\(rule)"))
    }

    func clearExtension(_ id: String, secret name: String) async throws -> HubExtensionDetail {
        try await extensionDetail("DELETE", extensionPath("/\(id)/-/secrets/\(name)"))
    }
}

/// What the Enabled switch does, decided apart from the view so every hub/version case can be tested.
enum ExtensionEnabledReason: Equatable {
    case ordinary
    case packAlone
    case packFollows
    case packRestores([String])

    var text: String {
        switch self {
        case .ordinary:
            return String(localized: "When off, this extension’s capabilities are unavailable. Your configuration is kept.")
        case .packAlone:
            return String(localized: "Turning the pack off turns off only the pack itself. Turn each member on or off on its own page.")
        case .packFollows:
            return String(localized: "Turning the pack off turns off its members too, and they stop running. Turning it back on turns on the members it turned off; a member you turn on or off yourself stays as you set it.")
        case .packRestores(let names):
            let names = ExtensionText.list(names)
            return String(localized: "Turning the pack back on turns on \(names) again. A member you turn on or off yourself stays as you set it.")
        }
    }
}

/// What a plugin is called and says in the settings.
enum ExtensionText {
    /// Names in a row, with the language's list separator (「、」 in Chinese): a, b.
    static func list(_ items: [String]) -> String {
        items.joined(separator: String(localized: "、", comment: "Separator between list items"))
    }

    /// The same precedence as the web: an off pack with no recorded members keeps the general follow explanation.
    static func enabledReason(for detail: HubExtensionDetail, memberNames: [String: String]) -> ExtensionEnabledReason {
        guard detail.extensionPack?.isEmpty == false else { return .ordinary }
        guard detail.packMembersFollow == true else { return .packAlone }
        if detail.plugin.enabled == false, let packOff = detail.packOff, !packOff.isEmpty {
            let names = packOff.map { id in
                memberNames[id].flatMap { $0.isEmpty ? nil : $0 } ?? id
            }
            return .packRestores(names)
        }
        return .packFollows
    }

    /// To the user a plugin is on or off (#1684, as the web and Android since #1670): an idle one starts by itself when
    /// it is used, so running and idle are both On; whether it runs right now is the detail page's small print
    /// (`runNote`). hub's `status` values are unchanged.
    static func state(_ p: HubExtension) -> String {
        if let note = nodeStatusNote(p) { return note }
        return switch p.status {
        case "running", "stopped": String(localized: "On [Herdr Notice 56410f]", comment: "Extension state: on")
        case "starting": String(localized: "Starting [Session Modes 087739]")
        case "needs_setup": String(localized: "Needs Setup")
        case "disabled": String(localized: "Off [Extensions Model 4e6fd0]", comment: "Extension state: off")
        case "incompatible": String(localized: "Not available on this hub")
        case "error": String(localized: "Something Went Wrong")
        default: String(localized: "Unknown [Connectors Views 93e474]")
        }
    }

    /// One line for an extension whose work happens on computers, from the hub's aggregate: "Running on 2 machines",
    /// with the abnormal or offline count when there is one. Nil without a node summary, so the hub-process wording stands.
    /// The hub ships nodeStatus only while the aggregate drives status, so each headline count is non-zero.
    static func nodeStatusNote(_ p: HubExtension) -> String? {
        guard let s = p.nodeStatus, s.total > 0 else { return nil }
        let offline = s.offline > 0 ? " · " + String(localized: "\(s.offline) machines offline") : ""
        switch p.status {
        case "running":
            var line = String(localized: "Running on \(s.running) machines", comment: "Node extension: machines running it")
            if s.abnormal > 0 { line += " · " + String(localized: "\(s.abnormal) machines have an issue") }
            return line + offline
        case "error":
            let main = String(localized: "\(s.abnormal) machines have an issue")
            return s.offline > 0 ? main + " · " + String(localized: "\(s.offline) machines offline") : main
        case "starting":
            return String(localized: "Starting on \(s.starting) machines") + offline
        case "stopped":
            // All offline: no machine is merely stopped, so the offline count is the headline rather than "Stopped on 0".
            if s.stopped == 0 && s.offline > 0 { return String(localized: "\(s.offline) machines offline") }
            return String(localized: "Stopped on \(s.stopped) machines") + offline
        default:
            return nil
        }
    }

    /// Where a reference's value comes from: "From <provider> · <item>"; the reference itself once its provider is gone
    /// (the hub then answers its id and name empty).
    static func referenceState(_ r: SecretReference) -> String {
        let provider = r.providerName.isEmpty ? r.provider : r.providerName
        guard !provider.isEmpty else { return r.title.flatMap { $0.isEmpty ? nil : $0 } ?? r.reference }
        let from = String(localized: "From \(provider)", comment: "A secret that holds a secret provider's reference")
        guard let title = r.title, !title.isEmpty else { return from }
        return from + " · " + title
    }

    /// What the header's "Still needs" line opens (#8853, #28972), from what the hub says in fields rather than words.
    /// Nil when nothing is needed or the page can set none of it (a dependency, a configuration an upgrade no longer
    /// takes, manager.json's): the line stays plain text.
    /// 1. `setup`: what the extension itself says it lacks, in the order to fill it in (the voice extension's
    ///    `GET …/info` `setup`). A code is the name of a top-level settings field or of a secret, or several joined by
    ///    `_and_` (`url_and_key`); the first of them that is empty, or not set, is the target.
    /// 2. The first secret not set that is required, then the first required top-level field without a value.
    /// 3. A secret the line names by its title, for a hub that says no more (`setupSecret`, the web's rule).
    static func setupTarget(_ d: HubExtensionDetail, setup: [String] = []) -> ExtensionSetupTarget? {
        guard !d.readOnly, let needs = d.plugin.needsSetup, !needs.isEmpty else { return nil }
        let fields = d.form.filter { $0.type != "object" && !$0.isEntryList && !$0.isObjectList }
        func unset(_ field: String) -> Bool {
            switch d.config[field] {
            case nil, .null?: true
            case .string(let s)?: s.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            case .array(let a)?: a.isEmpty
            default: false
            }
        }
        for name in setup.flatMap({ $0.components(separatedBy: "_and_") }) {
            if fields.contains(where: { $0.name == name }), unset(name) { return .field(name) }
            if let s = d.secrets.first(where: { !$0.isEntrySecret && $0.name == name }), !s.set { return .secret(s) }
        }
        if let s = d.secrets.first(where: { !$0.set && $0.required == true }) { return .secret(s) }
        if let f = fields.first(where: { $0.required == true && unset($0.name) }) { return .field(f.name) }
        return setupSecret(needs: needs, secrets: d.secrets).map(ExtensionSetupTarget.secret)
    }

    /// The secret the header's "Still needs" line opens (#8853): the first one not set that is required or that the line
    /// names (the hub writes a missing secret's own title into `needs_setup`). Nil when nothing it names is a secret to set
    /// here (a dependency, a configuration an upgrade no longer takes): the line stays plain text. Web: `setupSecret`.
    /// `setupTarget` asks it last, after what the hub says in fields.
    static func setupSecret(needs: [String]?, secrets: [ExtensionSecret]) -> ExtensionSecret? {
        guard let needs, !needs.isEmpty else { return nil }
        return secrets.first { s in
            !s.set && (s.required == true || (!s.title.isEmpty && needs.contains { $0.contains(s.title) }))
        }
    }

    /// A secret's row: set (with its last four characters when the hub gives them, #5906), or not set (required).
    static func secretState(_ s: ExtensionSecret) -> String {
        if let r = s.reference { return String(localized: "From \(r.providerName.isEmpty ? r.provider : r.providerName)", comment: "A secret that holds a secret provider's reference") }
        guard s.set else { return s.required == true ? String(localized: "Not set (required)") : String(localized: "Not set") }
        guard let hint = s.hint, !hint.isEmpty else { return String(localized: "Set") }
        return String(localized: "Set · ends in \(hint)", comment: "A secret that is set, with its last four characters")
    }

    /// An entry or object-list row's display title, as the web's: its `prefix` or `name` (whichever is declared first
    /// and set), else its first nonempty declared text field, else a localized numbered label.
    static func entryTitle(list: ExtensionField, entry: [String: JSONValue], index: Int) -> String {
        let fields = list.items?.fields ?? []
        for preferred in [true, false] {
            for field in fields {
                if preferred && field.name != "prefix" && field.name != "name" { continue }
                if case .string(let raw) = entry[field.name] {
                    let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
                    if !trimmed.isEmpty { return trimmed }
                }
            }
        }
        return String(localized: "Entry \(index + 1)")
    }

    /// A plain object list row's line under its title, as the web's: its chat, launcher, model and thinking effort.
    static func objectRowSummary(_ row: [String: JSONValue]) -> String {
        let text = { (key: String) -> String? in if case .string(let s)? = row[key] { s } else { nil } }
        let effort = text("effort").flatMap { $0.isEmpty ? nil : ExtensionModelFields.effortTitle($0) }
        return [text("target"), text("launcher"), text("model"), effort]
            .compactMap { $0 }
            .filter { !$0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }
            .joined(separator: " · ")
    }

    /// The secret sheet's title: both entry and secret for a dynamic entry secret, or the secret's own label.
    static func secretSheetTitle(_ secret: ExtensionSecret, fallbackEntryTitle: String? = nil) -> String {
        let secretLabel = secret.title.isEmpty ? secret.name : secret.title
        guard secret.isEntrySecret else { return secretLabel }
        let entry = [secret.entryTitle, fallbackEntryTitle]
            .compactMap { $0?.trimmingCharacters(in: .whitespacesAndNewlines) }
            .first { !$0.isEmpty }
        guard let entry else { return secretLabel }
        return "\(entry) · \(secretLabel)"
    }

    /// A secret provider's "Used By" row title, appending the live entry's display title when present.
    static func secretUserLabel(_ u: ExtensionSecretUser, machineName: (String) -> String) -> String {
        if u.kind == "launcher" {
            let name = u.launcherName ?? u.launcher ?? ""
            return u.machine.map { String(localized: "\(name) key on \(machineName($0))") } ?? String(localized: "\(name) key")
        }
        let base = "\(u.extensionName ?? u.extension ?? "") › \(u.secretTitle ?? u.secret ?? "")"
        if let entry = u.entryTitle?.trimmingCharacters(in: .whitespacesAndNewlines), !entry.isEmpty {
            return "\(base) (\(entry))"
        }
        return base
    }

    /// A secret provider's "Used By" reference detail line, prefixing the entry title when present.
    static func secretUserDetail(_ u: ExtensionSecretUser) -> String {
        if let entry = u.entryTitle?.trimmingCharacters(in: .whitespacesAndNewlines), !entry.isEmpty {
            return "\(entry) · \(u.reference)"
        }
        return u.reference
    }

    /// Whether an enabled plugin's program runs right now, under its description; nil for any other state.
    static func runNote(_ p: HubExtension) -> String? {
        if p.nodeStatus != nil { return nil } // the node status line already says where it runs
        return switch p.status {
        case "running": String(localized: "Running [Extensions Model 9273b8]")
        case "stopped": String(localized: "Not running; starts when needed")
        default: nil
        }
    }

    /// Broken: the state's dot is red (`ExtensionStateDot`: yellow waiting on the user, green on, gray otherwise).
    static func isProblem(_ p: HubExtension) -> Bool { p.status == "error" || p.status == "incompatible" }

    static func source(_ s: String?) -> String? {
        switch s {
        case "builtin": String(localized: "Built-in")
        case "hub.json": "manager.json"
        case "installed": String(localized: "Installed [Extension Market Views a8b6c3]")
        default: nil
        }
    }

    static func point(_ name: String) -> String {
        switch name {
        case "connectors": String(localized: "Connectors")
        case "voice": String(localized: "Voice Chat")
        // #13402: the two points this plan adds get owner-facing labels in the contribution lists; the server's
        // schedule/category titles are the row titles, these are the point's name beneath them (design section 14).
        case "schedules": String(localized: "Automatic run [Extensions Model 2486d7]")
        case "notification_categories": String(localized: "Alert [Extensions Model 318160]")
        default: name
        }
    }

    /// The row's value: its state (the version is on its page).
    static func summary(_ p: HubExtension, auth: ExtensionAuth? = nil) -> String {
        let base = p.upgrade?.state == "needs_permission" ? String(localized: "\(state(p)) · Update needs review") : state(p)
        // Not signed in (#4507): said after the state, as the hub's warning says it to older apps.
        guard p.enabled ?? true, let suffix = ExtensionAuthText.listSuffix(auth ?? p.auth) else { return base }
        return base + " · " + suffix // i18n-ignore
    }

    /// A permission's title; the hub's lines for command-line programs (#4507) in this app's words.
    static func permissionTitle(_ p: ExtensionPermission) -> String {
        guard p.key == "tools" else { return p.title }
        let more = p.title.contains("更多") // i18n-ignore: the hub's title for an upgrade's added programs
        return more ? String(localized: "Install more command-line programs") : String(localized: "Install command-line programs")
    }

    /// Under the form: which switches take effect at once (lists of machines, `ExtensionModel.saveNow`) and that the rest
    /// waits for Save. Nil when there is only such switches: the fields say so themselves, nothing waits for Save.
    static func saveFooter(_ fields: [ExtensionField]) -> String? {
        let all = fields.flatMap { $0.type == "object" ? ($0.fields ?? []) : [$0] }
        let now = all.filter { $0.items?.format == "machine" }.map { String(localized: "「\($0.label)」", comment: "A field's name in quotes") }
        if now.isEmpty { return String(localized: "When you're done, tap Save; the extension restarts after saving. Empty fields use the extension's defaults.") }
        if now.count == all.count { return nil }
        let names = list(now)
        return String(localized: "Switches in \(names) take effect right away. For the rest, tap Save when you're done; the extension restarts after saving. Empty fields use the extension's defaults.")
    }

    /// The Update section's line for a newer version: what happens to it (docs/extensions/extensions.md「Auto-upgrade」).
    static func upgradeDetail(_ u: ExtensionUpgrade) -> String {
        let why = u.detail.flatMap { $0.isEmpty ? nil : $0 }
        // A move to the official market is confirmed for its new source, whatever else changed (#36381).
        if u.movedFrom != nil, u.state == "needs_permission" || u.state == "off" {
            return why ?? String(localized: "Now provided by the official extension market")
        }
        switch u.state {
        case "needs_permission":
            // A rename is confirmed for the ID change, not for permissions: the hub's words, or ours for a version
            // Check for Updates found (#2511).
            if let renameTo = u.renameTo {
                return why ?? String(localized: "Changes the extension ID from \(u.id) to \(renameTo). Needs your confirmation; its settings and data stay.")
            }
            return morePermissions(u.addedPermissions ?? [])
        case "waiting_idle": return String(localized: "Updates automatically when the extension is idle")
        case "available": return String(localized: "Updates automatically later")
        case "off": return String(localized: "Auto-update is off")
        case "skipped" where u.skippedBy == "user":
            return String(localized: "You rolled back from this version to \(u.from), so it won't auto-update to it")
        case "skipped": return String(localized: "It didn't start after the last update, so it went back to \(u.from) and won't auto-update to this version")
        case "failed": return why.map { String(localized: "Didn't install: \($0)") } ?? String(localized: "Didn't install")
        case "incompatible": return why.map { String(localized: "Can't install on this hub: \($0)") } ?? String(localized: "Can't install on this hub")
        default: return ""
        }
    }

    /// The saved preference remains visible while upgrades are paused.
    static func autoUpgradeShown(_ p: HubExtension) -> Bool { p.autoUpgrade ?? true }

    /// Whether the line asks something of the user (its row opens the upgrade in the market).
    static func upgradeAction(_ u: ExtensionUpgrade) -> String? {
        switch u.state {
        case "needs_permission": return String(localized: "Review [Extensions Model 9fdfd7]")
        case "off", "skipped", "failed": return String(localized: "Update [Extensions Model 326f67]")
        default: return nil
        }
    }

    /// What a newer version asks for more, as the hub says it in its notice.
    static func morePermissions(_ added: [ExtensionPermission]) -> String {
        guard !added.isEmpty else { return String(localized: "Its permissions changed") }
        let lines = added.map { p in
            p.detail.flatMap { $0.isEmpty ? nil : $0 }.map { String(localized: "\(p.title) (\($0))", comment: "A permission and its detail") } ?? p.title
        }
        let all = list(lines)
        // One sentence per small count: the hub's notice says them with Chinese numerals (「要多一项权限」).
        return switch added.count {
        case 1: String(localized: "Needs 1 more permission: \(all)")
        case 2: String(localized: "Needs 2 more permissions: \(all)")
        case 3: String(localized: "Needs 3 more permissions: \(all)")
        case 4: String(localized: "Needs 4 more permissions: \(all)")
        case 5: String(localized: "Needs 5 more permissions: \(all)")
        default: String(localized: "Needs \(added.count) more permissions: \(all)")
        }
    }

    /// The last upgrade, when it is news of its own (asking and failing are the newer version's line).
    static func upgradeNote(_ n: ExtensionUpgradeNote) -> String? {
        switch n.kind {
        case "upgraded": return String(localized: "Auto-updated to \(n.to) (was \(n.from))")
        case "rolled_back": return String(localized: "\(n.to) didn't start; went back to \(n.from)")
        default: return nil
        }
    }

    /// Settings' row: how many, and how many need the user.
    static func listSummary(_ list: [HubExtension]?) -> String {
        guard let list else { return "" }
        if list.isEmpty { return String(localized: "None [V N C Pi P Diagnostics f12780]", comment: "No extensions") }
        let attention = list.filter { $0.status == "needs_setup" || isProblem($0) }.count
        return attention > 0 ? String(localized: "\(list.count) · \(attention) need you") : String(localized: "\(list.count) [Chats View cb60bd]")
    }
}

/// The second line of one Automatic runs row on an extension's page (#13402, design sections 8 and 14). The server
/// writes the rule words, the next-run phrase (`next_text`, T13402-10b) and the newest run's status words in the
/// request language and computes `state`; this only composes those server values with the localized Off/Held labels
/// and, for older hubs that omit `next_text`, formats the RFC 3339 next-run instant in the device zone with an
/// explicit GMT offset label. Clients never derive the owner's time zone or any state/status words.
enum ExtensionScheduleText {
    /// The row's composed secondary line: rule words · Next/Off/Held · Last status, joined with the app's middle dot.
    static func secondaryLine(_ schedule: ExtensionScheduleView,
                              now: Date = .now,
                              timeZone: TimeZone = .current,
                              locale: Locale = .current) -> String {
        var parts: [String] = [schedule.ruleText]
        switch schedule.state {
        case .off:
            parts.append(String(localized: "Off [Extensions Model 5f2275]"))
        case .held:
            parts.append(String(localized: "Waiting until the extension can run [Extensions Model 0441c1]"))
        case .on, .unknown:
            if let next = nextComponent(schedule, now: now, timeZone: timeZone, locale: locale) {
                parts.append(next)
            }
        }
        if let status = schedule.lastRun?.statusText?.trimmingCharacters(in: .whitespaces), !status.isEmpty {
            parts.append(String(localized: "Last: \(status)"))
        }
        return parts.filter { !$0.isEmpty }.joined(separator: " · ")
    }

    /// The complete Next component of the row.
    ///
    /// When the hub sends `next_text` (T13402-10b) it is one server-worded phrase in the request language built
    /// from the owner's configured time zone — the same zone the scheduler matches cron rules in — and it already
    /// carries the localized "Next" wrapper and an explicit GMT offset label (for example `Next: Mon, Dec 7, 07:00
    /// GMT+8`). It is shown verbatim; the client must not reformat `next_run` in the device zone, which could
    /// disagree with the server-worded rule when the device is elsewhere. Older hubs omit `next_text`: fall back to
    /// formatting `next_run` in the device zone and append `zoneLabel`, so the zone is stated explicitly rather
    /// than left implicit.
    static func nextComponent(_ schedule: ExtensionScheduleView,
                              now: Date = .now,
                              timeZone: TimeZone = .current,
                              locale: Locale = .current) -> String? {
        if let serverText = schedule.nextText?.trimmingCharacters(in: .whitespacesAndNewlines),
           !serverText.isEmpty {
            return serverText
        }
        guard let iso = schedule.nextRun,
              let wall = nextRunText(iso, now: now, timeZone: timeZone, locale: locale),
              let date = parse(iso) else {
            return nil
        }
        // Compose the argument first so the localized literal keeps the single-interpolation key `Next: %@`; the
        // zone label rides inside the argument, mirroring the server template `Next: {when} {zone}`.
        let timed = "\(wall) \(zoneLabel(timeZone, at: date))"
        return String(localized: "Next: \(timed)")
    }

    /// Formats a `next_run` RFC 3339 instant for the older-hub fallback: the time when it is the same day as `now`
    /// in `timeZone`, otherwise the abbreviated month, day and time. Nil when the string is not a parseable RFC 3339 date.
    static func nextRunText(_ iso: String, now: Date, timeZone: TimeZone, locale: Locale) -> String? {
        guard let date = parse(iso) else { return nil }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = timeZone
        let sameDay = calendar.isDate(date, inSameDayAs: now)
        // Build the style through the initializer so the zone/locale override is the format's own, not the
        // `timeZone(_:)` component-style builder (which takes a `Symbol.TimeZone`).
        let style = sameDay
            ? Date.FormatStyle(date: nil, time: .shortened, locale: locale, calendar: calendar, timeZone: timeZone)
            : Date.FormatStyle(date: .abbreviated, time: .shortened, locale: locale, calendar: calendar, timeZone: timeZone)
        return date.formatted(style)
    }

    /// Explicit, locale-independent UTC offset label for the older-hub fallback, shaped like the server's
    /// `scheduleZoneLabel`: `GMT+0`, `GMT+8`, `GMT-5` or `GMT+5:30`. The offset is read at the instant so a DST
    /// transition carries the offset actually in effect for the next run.
    static func zoneLabel(_ timeZone: TimeZone, at date: Date) -> String {
        let seconds = timeZone.secondsFromGMT(for: date)
        let sign = seconds < 0 ? "-" : "+"
        let absolute = abs(seconds)
        let hours = absolute / 3_600
        let minutes = (absolute % 3_600) / 60
        return minutes == 0 ? "GMT\(sign)\(hours)" : "GMT\(sign)\(hours):\(minutes)"
    }

    /// Parses the RFC 3339 strings the wire carries (whole seconds, or fractional seconds).
    static func parse(_ iso: String) -> Date? {
        iso8601.date(from: iso) ?? iso8601Fractional.date(from: iso)
    }

    nonisolated(unsafe) private static let iso8601: ISO8601DateFormatter = {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime]
        return formatter
    }()

    nonisolated(unsafe) private static let iso8601Fractional: ISO8601DateFormatter = {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return formatter
    }()
}

/// Settings › Extensions: only the current assistant's installed extensions.
@Observable final class ExtensionsModel {
    struct Deps {
        var api: () -> APIClient?
        var auth: ExtensionAuthStore = .shared
        static var live: Deps { .init(api: { AppModel.shared.api }) }
    }

    private(set) var plugins: [HubExtension]?
    private(set) var roster: ManagerRoster?
    private(set) var manager: String?
    private(set) var markets = false
    private(set) var loading = false
    private(set) var error: String?
    private(set) var missing = false
    @ObservationIgnored private let deps: Deps
    @ObservationIgnored private var context: APIClient?
    @ObservationIgnored private var read = 0

    init(deps: Deps = .live) { self.deps = deps }

    /// Kept for callers that inspect grouping; a current-assistant list never groups.
    var groups: [ManagerGroup<HubExtension>]? { nil }
    func manager(of p: HubExtension) -> String? { manager }

    func load() async {
        guard let api = deps.api()?.currentAssistantSettings() else { return }
        if !api.sameSettingsScope(as: context) {
            plugins = nil
            markets = false
            roster = nil
            error = nil
        }
        context = api
        manager = api.managerID
        read += 1
        let revision = read
        loading = true
        defer { if revision == read { loading = false } }
        do {
            async let managers = ManagerRoster.read(api.manager(nil), keeping: roster)
            let list = try await api.pluginList()
            let roster = await managers
            guard revision == read, !Task.isCancelled, api.sameSettingsScope(as: deps.api()) else { return }
            self.roster = roster
            plugins = ManagerRoster.settingsItems(list.plugins, roster: roster, manager: manager, stamped: { $0.manager }).sorted {
                ExtensionPopularity.precedes(downloads: $0.downloads, name: $0.name, identity: $0.listKey,
                                             downloads: $1.downloads, name: $1.name, identity: $1.listKey)
            }
            for p in plugins ?? [] where p.auth != nil { deps.auth.received(p.id, p.auth, manager: manager) }
            markets = list.markets
            error = nil
            missing = false
            // An extension installed, upgraded or removed since: the marks of the conversations one opened read theirs
            // again the next time one appears (#10358).
            OpenerIcons.shared.stale()
        } catch {
            guard revision == read, !Task.isCancelled, api.sameSettingsScope(as: deps.api()) else { return }
            self.error = error.localizedDescription
            missing = (error as? APIError)?.status == 404
        }
    }
}

/// What saving a secret came to: saved, stopped with the hub's words for the sheet to show (`ExtensionModel.refusal`),
/// or failed otherwise (the page's error says why).
nonisolated enum ExtensionSecretSave: Equatable, Sendable {
    case saved
    case refused(String)
    case failed
}

/// What the header's "Still needs" line opens (`ExtensionText.setupTarget`): a secret's sheet, or a top-level settings
/// field by name, which the form scrolls to and gives the keyboard.
nonisolated enum ExtensionSetupTarget: Equatable, Sendable {
    case secret(ExtensionSecret)
    case field(String)
}

/// Settings › Extensions › one: its switch, its form (a draft saved as a whole), its secrets.
@Observable final class ExtensionModel {
    struct Deps {
        var api: () -> APIClient?
        var drafts: ExtensionDrafts = ExtensionDrafts()
        static var live: Deps { .init(api: { AppModel.shared.api }, drafts: .shared) }
    }

    let id: String
    /// Whose copy this page is (another manager's: every request names it); nil: the default manager's.
    let manager: String?
    /// That manager's name, for the page to say whose copy it is (nil on the default's page).
    private(set) var managerName: String?
    private(set) var detail: HubExtensionDetail?
    private(set) var loading = false
    private(set) var saving = false
    private(set) var error: String?
    private(set) var changingContribution: String?
    private(set) var changingEnabled = false
    private(set) var changingAutoUpgrade = false
    var disableConfirmation: ExtensionDisableConfirmation?
    /// Kept during dismissal so the dialog's title, actions and member list cannot change or go blank.
    private(set) var disableDialog: ExtensionDisableDialog?
    private(set) var disableDialogPresented = false
    private(set) var disableDialogGeneration = 0
    var packDisablePresented: Bool {
        guard disableDialogPresented, case .pack? = disableDialog else { return false }
        return true
    }
    /// A pack's members by the names they're installed under (#4122), read only for a pack; a member not installed keeps its id.
    private(set) var memberNames: [String: String] = [:]
    /// The hub's word on a field it refused, by its dotted path ("proxy.host").
    private(set) var fieldErrors: [String: String] = [:]
    /// The extension's own word on the settings it refused when they were saved (#5906), under the form; nothing was saved.
    private(set) var formError: String?
    /// What the extension itself says it still lacks while it needs setup (`loadSetup`), for the "Still needs" line.
    private(set) var setupCodes: [String] = []
    /// The settings field (dotted path) the "Still needs" line asked for: the page scrolls to it and its row takes the
    /// keyboard, then clears it.
    var askedField: String?
    /// The configuration being edited; saved as a whole (PUT replaces it).
    var draft: [String: JSONValue] = [:] { didSet { keepDraft() } }
    /// UI-only stable keys for each entry list's rows (saved entries use `_id`, unsaved ones a local key); never enters JSON.
    private(set) var entryKeys: [String: [String]] = [:]
    /// What number fields hold as typed, by path, until they read as a number.
    var numberText: [String: String] = [:] { didSet { keepDraft() } }
    /// The hub's launchers for the form's launcher pickers (format launcher), read once the form has one: nil before,
    /// or when they could not be read (the field is typed then).
    private(set) var launchers: [LauncherView]?
    private(set) var loadingLaunchers = false
    /// The model lists the form's model and effort pickers read (#26266), by launcher and computer.
    let modelCatalogs = ExtensionModelCatalogs()
    @ObservationIgnored private let deps: Deps
    @ObservationIgnored private var draftKey: ExtensionDrafts.Key?
    @ObservationIgnored private var nextEntryKey = 0

    nonisolated static let defaultMaxEntries = 32
    /// A plain object list without `max_items` holds at most this many rows (the hub's limit, #26266).
    nonisolated static let defaultMaxObjectRows = 64

    init(id: String, manager: String? = nil, deps: Deps = .live) {
        self.id = id
        self.manager = manager
        self.deps = deps
    }

    /// The client for this page's requests: its manager named on each.
    private var api: APIClient? { deps.api()?.manager(manager) }

    var requiredEntryLists: Set<String> {
        Set((detail?.form ?? []).filter { $0.isEntryList && $0.required == true }.map(\.name))
    }

    /// The lists whose explicit `[]` is a value the hub must get: required entry lists, and plain object lists that are
    /// required or have default rows (an empty list there turns the defaults off, #26266).
    var keptEmptyLists: Set<String> {
        requiredEntryLists.union((detail?.form ?? []).filter { f in
            f.isObjectList && (f.required == true || !(f.default?.array ?? []).isEmpty)
        }.map(\.name))
    }

    var dirty: Bool {
        guard let detail else { return !numberProblems.isEmpty }
        let kept = keptEmptyLists
        return Self.compact(draft, requiredEntryLists: kept) != Self.compact(detail.config, requiredEntryLists: kept)
            || !numberProblems.isEmpty
    }

    /// Number fields typed into that do not read as one, by path.
    var numberProblems: [String: String] {
        numberText.compactMapValues { text in
            text.trimmingCharacters(in: .whitespaces).isEmpty || Double(text.trimmingCharacters(in: .whitespaces)) != nil ? nil : String(localized: "Must be a number")
        }
    }

    var canSave: Bool { dirty && numberProblems.isEmpty && !saving && !changingEnabled && !changingAutoUpgrade && changingContribution == nil }

    func load() async {
        guard !loading else { return }
        loading = true
        defer { loading = false }
        if let api {
            let source = api.group.isEmpty ? "url:" + api.config.url.absoluteString : "group:" + api.group
            draftKey = .init(source: source, id: id, manager: manager)
        }
        let (whose, base) = (managerName == nil ? manager : nil, deps.api())
        async let name = ManagerRoster.name(of: whose, base)
        await run(preservingDraft: true) { api in try await api.plugin(self.id) }
        if detail?.extensionPack?.isEmpty == false, let list = try? await api?.plugins() {
            memberNames = ExtensionPackMemberLine.names(list)
        }
        if let name = await name { managerName = name }
    }

    /// Reads the launchers when the form has a launcher field and they aren't in yet. GET /api/v1/launchers asks every
    /// machine (up to half a minute), so it runs apart from load. They are the model providers of this copy's manager
    /// (the current assistant's in Settings, Models › Providers and Keys), whose extension picks one: asked of it, as the
    /// page's other requests.
    func loadLaunchersIfNeeded() async {
        // A model field reads its launcher sibling's list and says when that launcher is gone, so it needs them too.
        let needs = { (f: ExtensionField) in f.picksLauncher || f.picksModel }
        guard launchers == nil, !loadingLaunchers, let form = detail?.form,
              form.contains(where: {
                  needs($0) || ($0.fields ?? []).contains(where: needs) || ($0.items?.fields ?? []).contains(where: needs)
              }),
              let api else { return }
        loadingLaunchers = true
        defer { loadingLaunchers = false }
        launchers = try? await api.allLaunchers()
    }

    /// A pack with enabled members asks first; the detail-backed Toggle stays on until the answer is confirmed.
    func requestEnabled(_ on: Bool) async {
        if !on, let detail, detail.extensionPack?.isEmpty == false, detail.packMembersFollow == true,
           let packOn = detail.packOn, !packOn.isEmpty {
            guard !packDisablePresented, disableConfirmation == nil, !changingEnabled,
                  changingContribution == nil, !saving, !detail.readOnly else { return }
            let confirmation = ExtensionPackDisableConfirmation(packName: detail.plugin.name, members: packOn.map(\.displayName))
            disableDialog = .pack(confirmation)
            disableDialogGeneration += 1
            disableDialogPresented = true
            return
        }
        await setEnabled(on)
    }

    func dismissDisableConfirmation(generation: Int? = nil) {
        // A dismissing sheet's callback can arrive after its replacement is already up; it must not dismiss that one.
        guard generation == nil || generation == disableDialogGeneration else { return }
        disableDialogPresented = false
        disableConfirmation = nil
    }

    func confirmPackDisable() async {
        // confirmationDialog can close before running the button: do not gate the write on its presentation state.
        disableDialogPresented = false
        await setEnabled(false)
    }

    func setEnabled(_ on: Bool, cascade: Bool = false) async {
        guard !changingEnabled, changingContribution == nil, !saving, detail?.readOnly == false else { return }
        changingEnabled = true
        defer { changingEnabled = false }
        do {
            guard let api else { throw APIError(status: 0, message: String(localized: "Not connected to the hub yet")) }
            let d = try await api.setExtension(id, enabled: on, cascade: cascade)
            applyDetail(d, preservingDraft: true)
            disableConfirmation = nil
            disableDialogPresented = false
        } catch let e as APIError where !on && !cascade && e.code == "has_dependents" {
            let confirmation = ExtensionDisableConfirmation(error: e)
            disableConfirmation = confirmation
            disableDialog = .dependents(confirmation)
            disableDialogGeneration += 1
            disableDialogPresented = true
            error = nil
        } catch {
            disableDialogPresented = false
            self.error = error.localizedDescription
        }
    }

    func confirmDisable() async {
        disableConfirmation = nil
        disableDialogPresented = false
        await setEnabled(false, cascade: true)
    }

    func setContribution(_ contribution: ExtensionContributionSwitch, enabled: Bool) async {
        guard changingContribution == nil, !changingEnabled, !saving, contribution.canDisable, detail?.readOnly == false else { return }
        changingContribution = contribution.id
        defer { changingContribution = nil }
        do {
            guard let api else { throw APIError(status: 0, message: String(localized: "Not connected to the hub yet")) }
            let d = try await api.setExtensionContribution(id, point: contribution.point, id: contribution.contributionID, enabled: enabled)
            applyDetail(d, preservingDraft: true)
        } catch {
            self.error = error.localizedDescription
        }
    }

    func setAutoUpgrade(_ on: Bool) async {
        guard !changingAutoUpgrade, !loading, !saving, !changingEnabled, changingContribution == nil,
              let detail, ExtensionSettingsPolicy(detail: detail).canAutoUpgrade else { return }
        changingAutoUpgrade = true
        defer { changingAutoUpgrade = false }
        await run(preservingDraft: true) { api in try await api.setExtension(self.id, autoUpgrade: on) }
    }

    func save() async -> Bool {
        guard canSave else { return false }
        saving = true
        defer { saving = false }
        fieldErrors = [:]
        formError = nil
        let payload = Self.compact(draft, requiredEntryLists: keptEmptyLists)
        let ok = await run(refused: { self.formError = $0 }) { api in try await api.setExtension(self.id, config: payload) }
        if ok { numberText = [:] }
        return ok
    }

    /// Saves one field at once (a machine's switch) on top of what the hub has using `preserve_entries=1`, so stale
    /// immediate writes never clobber entries added elsewhere; other unsaved edits stay in the draft.
    func saveNow(_ value: JSONValue?, at path: [String]) async {
        guard let saved = detail?.config else { return }
        let wasDirty = dirty
        let editing = draft
        let editingKeys = entryKeys
        let requiredLists = keptEmptyLists
        set(value, at: path) // shows at once
        saving = true
        defer { saving = false }
        formError = nil
        let key = Self.fieldPath(path)
        let ok = await run(refused: { self.formError = $0 }) { api in
            try await api.setExtension(self.id, config: Self.compact(Self.setting(saved, path[...], value), requiredEntryLists: requiredLists), preserveEntries: true)
        }
        // A retry that succeeds clears this field's refusal; errors on fields still being edited stay.
        if ok { fieldErrors.removeValue(forKey: key) }
        if ok, !wasDirty {
            // Clean draft adopts the hub's fresh config and entry keys (including entries added elsewhere).
            return
        }
        // Keep other unsaved edits (or roll back the failed switch) along with their stable entry keys.
        entryKeys = editingKeys
        let freshValue = ok ? (detail.flatMap { Self.value(in: $0.config, path) }) : Self.value(in: saved, path)
        draft = Self.setting(editing, path[...], freshValue)
    }

    /// Appends an empty unsaved entry to `listName`, keeping a stable UI-only key that never enters JSON.
    func addEntry(to listName: String) {
        guard let field = detail?.form.first(where: { $0.name == listName && $0.isEntryList }) else { return }
        let entries = Self.entryItems(in: draft, at: [listName])
        let maxItems = field.maxItems ?? Self.defaultMaxEntries
        guard entries.count < maxItems else { return }
        let existingKeys = entryKeys[listName] ?? entries.map { Self.entryID(of: $0) ?? nextLocalEntryKey() }
        let nextEntries: [JSONValue] = entries.map(JSONValue.object) + [.object([:])]
        entryKeys[listName] = existingKeys + [nextLocalEntryKey()]
        fieldErrors.removeValue(forKey: listName)
        draft = Self.setting(draft, [listName][...], .array(nextEntries))
    }

    /// Removes the entry identified by its stable `key` from `listName` in the draft only (persisted on Save).
    func removeEntry(from listName: String, key: String) {
        guard let field = detail?.form.first(where: { $0.name == listName && $0.isEntryList }) else { return }
        let entries = Self.entryItems(in: draft, at: [listName])
        let minItems = field.minItems ?? 0
        if field.required == true && entries.count <= minItems { return }
        let existingKeys = entryKeys[listName] ?? entries.enumerated().map { entryKey(for: listName, at: $0.offset, entry: $0.element) }
        guard let index = existingKeys.firstIndex(of: key), entries.indices.contains(index) else { return }
        var remaining = entries
        remaining.remove(at: index)
        var remainingKeys = existingKeys
        remainingKeys.remove(at: index)
        let nextValue: JSONValue? = (remaining.isEmpty && field.required != true) ? nil : .array(remaining.map(JSONValue.object))
        entryKeys[listName] = remainingKeys
        let prefix = "\(listName)["
        fieldErrors = fieldErrors.filter { $0.key != listName && !$0.key.hasPrefix(prefix) }
        numberText = Self.shiftedNumberText(numberText, list: listName, removing: index)
        draft = Self.setting(draft, [listName][...], nextValue)
    }

    /// Number text typed into a list's rows follows them when one goes: the removed row's is dropped and later rows'
    /// move up one (`accounts[2].port` → `accounts[1].port`), so nothing stale blocks Save or shows on another row.
    nonisolated static func shiftedNumberText(_ text: [String: String], list: String, removing index: Int) -> [String: String] {
        let prefix = "\(list)["
        var out: [String: String] = [:]
        for (key, value) in text {
            guard key.hasPrefix(prefix), let close = key.firstIndex(of: "]"),
                  let row = Int(key[key.index(key.startIndex, offsetBy: prefix.count)..<close]) else {
                out[key] = value
                continue
            }
            if row == index { continue }
            out[row > index ? "\(prefix)\(row - 1)\(key[close...])" : key] = value
        }
        return out
    }

    func entryKey(for listName: String, at index: Int, entry: [String: JSONValue]) -> String {
        if let keys = entryKeys[listName], keys.indices.contains(index) { return keys[index] }
        return Self.entryID(of: entry) ?? "entry-\(index)"
    }

    private func nextLocalEntryKey() -> String {
        nextEntryKey += 1
        return "new-entry-\(nextEntryKey)"
    }

    private func keysFor(detail: HubExtensionDetail, config: [String: JSONValue]) -> [String: [String]] {
        var out: [String: [String]] = [:]
        for field in detail.form where field.isEntryList {
            out[field.name] = Self.entryItems(in: config, at: [field.name]).map { Self.entryID(of: $0) ?? nextLocalEntryKey() }
        }
        for field in detail.form where field.isObjectList {
            out[field.name] = Self.objectListItems(in: config, field: field).map { _ in nextLocalEntryKey() }
        }
        return out
    }

    private func syncNextEntryKey(with map: [String: [String]]) {
        for list in map.values {
            for key in list where key.hasPrefix("new-entry-") {
                if let n = Int(key.dropFirst("new-entry-".count)) {
                    nextEntryKey = max(nextEntryKey, n)
                }
            }
        }
    }

    /// What the extension itself says it still lacks, for the "Still needs" line (`ExtensionText.setupTarget`, #28972):
    /// a voice extension's `GET …/info` `setup` codes (`url_and_key`, `url`, `key`), read while it needs setup. Empty
    /// for any other extension, once it needs nothing, and when they cannot be read (the line then goes by the detail).
    func loadSetup() async {
        guard let plugin = detail?.plugin, plugin.kind == "voice", plugin.enabled ?? true,
              !(plugin.needsSetup ?? []).isEmpty, let api else {
            setupCodes = []
            return
        }
        if case .info(let info) = await api.voiceInfo(id) { setupCodes = info.setup } else { setupCodes = [] }
    }

    /// Saves a secret. The value is only sent: never kept here, put in an error or logged.
    func setSecret(_ name: String, value: String) async -> ExtensionSecretSave {
        let value = value.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !value.isEmpty else { return .failed }
        var refusal: String?
        let ok = await run(preservingDraft: true, refused: { refusal = $0 }, refusalOf: Self.secretRefusal) { api in
            try await api.setExtension(self.id, secret: name, value: value)
        }
        return ok ? .saved : refusal.map(ExtensionSecretSave.refused) ?? .failed
    }

    /// Saves a provider's reference in a secret's place (docs/extensions/secret-providers.md).
    func setSecretReference(_ name: String, reference: String) async -> ExtensionSecretSave {
        let reference = reference.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !reference.isEmpty else { return .failed }
        var refusal: String?
        let ok = await run(preservingDraft: true, refused: { refusal = $0 }, refusalOf: Self.secretRefusal) { api in
            try await api.setExtension(self.id, secret: name, reference: reference)
        }
        return ok ? .saved : refusal.map(ExtensionSecretSave.refused) ?? .failed
    }

    /// Removes one of a provider's Always rules: the next hand-off it covered asks again.
    func removeHandoffRule(_ rule: String) async {
        await run(preservingDraft: true) { api in try await api.removeHandoffRule(self.id, rule: rule) }
    }

    func clearSecret(_ name: String) async {
        await run(preservingDraft: true) { api in try await api.clearExtension(self.id, secret: name) }
    }

    private func keepDraft() {
        guard let key = draftKey, detail != nil else { return }
        deps.drafts.values[key] = dirty ? .init(config: draft, numbers: numberText, entryKeys: entryKeys) : nil
    }

    private func applyDetail(_ d: HubExtensionDetail, preservingDraft: Bool) {
        let hasLiveEdits = preservingDraft && detail != nil && (dirty || !numberText.isEmpty)
        let editing = hasLiveEdits ? draft : nil
        let numbers = hasLiveEdits ? numberText : nil
        let liveKeys = hasLiveEdits ? entryKeys : nil
        let savedDraft = preservingDraft ? draftKey.flatMap { deps.drafts.values[$0] } : nil
        let kept = editing ?? savedDraft?.config
        let keptNumbers = numbers ?? savedDraft?.numbers
        let keptKeys = liveKeys ?? savedDraft?.entryKeys
        detail = d
        let nextConfig = kept ?? d.config
        if let keptKeys, kept != nil {
            syncNextEntryKey(with: keptKeys)
            entryKeys = keptKeys
        } else {
            entryKeys = keysFor(detail: d, config: nextConfig)
        }
        draft = nextConfig
        numberText = keptNumbers ?? [:]
        error = nil
    }

    /// Takes the new configuration on save; reloading and non-configuration actions keep the unsaved draft.
    /// `refused` takes the extension's own word when its check stopped the change (`refusal`, or for a secret
    /// `secretRefusal`); without it that is the page's error.
    @discardableResult private func run(preservingDraft: Bool = false, refused: ((String) -> Void)? = nil,
                                        refusalOf: (Error) -> String? = ExtensionModel.refusal,
                                        _ call: @escaping (APIClient) async throws -> HubExtensionDetail) async -> Bool {
        do {
            guard let api else { throw APIError(status: 0, message: String(localized: "Not connected to the hub yet")) }
            let d = try await call(api)
            applyDetail(d, preservingDraft: preservingDraft)
            return true
        } catch let e as APIError where e.code == "invalid_config" {
            let field = e.fields["field"] ?? ""
            let message = e.fields["message"] ?? e.message
            if !field.isEmpty && Self.drawnPaths(in: detail?.form ?? [], draft: draft).contains(field) {
                fieldErrors = [field: message]
                formError = nil
            } else {
                fieldErrors = [:]
                formError = message
            }
            error = nil
            return false
        } catch {
            if let refused, let words = refusalOf(error) {
                refused(words)
                self.error = nil
            } else {
                self.error = error.localizedDescription
            }
            return false
        }
    }

    /// The hub's words when a change of the settings or a secret was stopped before it was saved (#5906): the
    /// extension checked it and said no (check_failed, its own words), it was asked too often (check_rate_limited), or
    /// the settings changed meanwhile (settings_moved). nil for any other error.
    nonisolated static func refusal(_ error: Error) -> String? {
        guard let e = error as? APIError, let code = e.code,
              ["check_failed", "check_rate_limited", "settings_moved"].contains(code) else { return nil }
        let words = e.message.trimmingCharacters(in: .whitespacesAndNewlines)
        return words.isEmpty ? String(localized: "The extension didn't accept this change") : words
    }

    /// The words a secret's sheet shows, under what was typed, when the hub did not save it: an extension's
    /// `refusal`, or the hub's own answer about this secret. `needs_url`: a key that is only ever sent to an address
    /// still empty in the settings (the realtime voice extension's Key and TTS Key before their addresses, a direct
    /// usage source's key); `invalid_secret`: a value or reference it does not take. They were the page's error under
    /// the sheet, so Save seemed to do nothing. nil for any other error, which stays the page's.
    nonisolated static func secretRefusal(_ error: Error) -> String? {
        if let words = refusal(error) { return words }
        guard let e = error as? APIError, let code = e.code, ["needs_url", "invalid_secret"].contains(code) else { return nil }
        let words = e.message.trimmingCharacters(in: .whitespacesAndNewlines)
        return words.isEmpty ? String(localized: "The extension didn't accept this change") : words
    }

    // MARK: the draft by path

    nonisolated static func isArrayIndex(_ part: String) -> Bool {
        guard !part.isEmpty else { return false }
        if part == "0" { return true }
        return part.first != "0" && part.allSatisfy { $0.isASCII && $0.isNumber }
    }

    /// Dotted field path with entry indexes in the hub's validation-error form: `accounts[0].address`.
    nonisolated static func fieldPath(_ path: [String]) -> String {
        var out = ""
        for part in path {
            if isArrayIndex(part) {
                out += "[\(part)]"
            } else if out.isEmpty {
                out = part
            } else {
                out += ".\(part)"
            }
        }
        return out
    }

    nonisolated static func entryItems(in config: [String: JSONValue], at path: [String]) -> [[String: JSONValue]] {
        guard case .array(let items)? = value(in: config, path) else { return [] }
        return items.compactMap(\.object)
    }

    nonisolated static func entryID(of entry: [String: JSONValue]) -> String? {
        guard case .string(let id)? = entry["_id"], !id.isEmpty else { return nil }
        return id
    }

    /// The validation-error path of every field the form draws (plain fields, groups, and entry-list rows).
    nonisolated static func drawnPaths(in form: [ExtensionField], draft: [String: JSONValue] = [:]) -> Set<String> {
        var out: Set<String> = []
        for field in form {
            if field.type == "object" {
                for sub in field.fields ?? [] { out.insert("\(field.name).\(sub.name)") }
            } else if field.isEntryList {
                out.insert(field.name)
                let entries = entryItems(in: draft, at: [field.name])
                let subFields = field.items?.fields ?? []
                for index in entries.indices {
                    out.insert("\(field.name)[\(index)]._id")
                    for sub in subFields { out.insert("\(field.name)[\(index)].\(sub.name)") }
                }
            } else if field.isObjectList {
                out.insert(field.name)
                let subFields = field.items?.fields ?? []
                for index in objectListItems(in: draft, field: field).indices {
                    for sub in subFields { out.insert("\(field.name)[\(index)].\(sub.name)") }
                }
            } else {
                out.insert(field.name)
            }
        }
        return out
    }

    /// The draft's value at path; inside a plain object list that has no saved rows, its default rows' (#26266).
    func value(_ path: [String]) -> JSONValue? {
        if path.count > 1, draft[path[0]] == nil, let list = objectListField(path[0]), let rows = list.default {
            return Self.value(in: [path[0]: rows], path)
        }
        return Self.value(in: draft, path)
    }

    nonisolated static func value(in obj: [String: JSONValue], _ path: [String]) -> JSONValue? {
        var cur: JSONValue = .object(obj)
        for key in path {
            switch cur {
            case .array(let list):
                guard isArrayIndex(key), let index = Int(key), list.indices.contains(index) else { return nil }
                cur = list[index]
            case .object(let dict):
                guard let next = dict[key] else { return nil }
                cur = next
            default:
                return nil
            }
        }
        return cur == .null ? nil : cur
    }

    /// Sets (nil: removes) the value at path; an emptied group goes too. Numeric segments address entry rows. A row of
    /// a plain object list still on its default rows makes them the saved list first, so the list stays whole.
    func set(_ value: JSONValue?, at path: [String]) {
        fieldErrors.removeValue(forKey: Self.fieldPath(path))
        draft = Self.setting(materializingDefaultRows(draft, for: path), path[...], value)
    }

    /// Sets several fields of one object or list row (`scope`: its path; [] the top level) in one change of the draft.
    func set(_ updates: [String: JSONValue?], in scope: [String]) {
        var next = materializingDefaultRows(draft, for: scope + [""])
        for (key, value) in updates {
            let path = scope + [key]
            fieldErrors.removeValue(forKey: Self.fieldPath(path))
            next = Self.setting(next, path[...], value)
        }
        draft = next
    }

    private func materializingDefaultRows(_ config: [String: JSONValue], for path: [String]) -> [String: JSONValue] {
        guard path.count > 1, config[path[0]]?.array == nil, let list = objectListField(path[0]) else { return config }
        var out = config
        out[path[0]] = .array(Self.objectListItems(in: config, field: list).map(JSONValue.object))
        return out
    }

    /// The object a field at path sits in, with its siblings: the top level, a group, or a list row (a default row of
    /// a plain object list with none saved).
    func scope(of path: [String]) -> [String: JSONValue] {
        let parent = Array(path.dropLast())
        if parent.isEmpty { return draft }
        return value(parent)?.object ?? [:]
    }

    // MARK: Plain object lists (#26266)

    private func objectListField(_ name: String) -> ExtensionField? {
        detail?.form.first { $0.name == name && $0.isObjectList }
    }

    /// A plain object list's rows: the saved (or edited) array, an explicit [] included, else the schema's default rows.
    nonisolated static func objectListItems(in config: [String: JSONValue], field: ExtensionField) -> [[String: JSONValue]] {
        (config[field.name]?.array ?? field.default?.array ?? []).compactMap(\.object)
    }

    func objectListRows(_ field: ExtensionField) -> [[String: JSONValue]] { Self.objectListItems(in: draft, field: field) }

    /// Every default row was removed: the list is an explicit [] that turns the defaults off, and Restore defaults shows.
    func objectListClearedToEmpty(_ field: ExtensionField) -> Bool {
        !(field.default?.array ?? []).isEmpty && draft[field.name]?.array?.isEmpty == true
    }

    /// The rows go in whole; no rows is nothing (the defaults apply) unless the list is required or has defaults.
    private func storeObjectList(_ field: ExtensionField, _ rows: [[String: JSONValue]]) {
        let keepsEmpty = field.required == true || !(field.default?.array ?? []).isEmpty
        draft = Self.setting(draft, [field.name][...], rows.isEmpty && !keepsEmpty ? nil : .array(rows.map(JSONValue.object)))
    }

    func addObjectListRow(to listName: String) {
        guard let field = objectListField(listName) else { return }
        let rows = objectListRows(field)
        guard rows.count < (field.maxItems ?? Self.defaultMaxObjectRows) else { return }
        let keys = entryKeys[listName] ?? rows.map { _ in nextLocalEntryKey() }
        entryKeys[listName] = keys + [nextLocalEntryKey()]
        fieldErrors.removeValue(forKey: listName)
        storeObjectList(field, rows + [[:]])
    }

    /// Removes a row by its UI key, in the draft only (persisted on Save); a row holds no secret, so nothing asks first.
    func removeObjectListRow(from listName: String, key: String) {
        guard let field = objectListField(listName) else { return }
        var rows = objectListRows(field)
        if field.required == true && rows.count <= (field.minItems ?? 0) { return }
        var keys = entryKeys[listName] ?? rows.indices.map { entryKey(for: listName, at: $0, entry: rows[$0]) }
        guard let index = keys.firstIndex(of: key), rows.indices.contains(index) else { return }
        rows.remove(at: index)
        keys.remove(at: index)
        entryKeys[listName] = keys
        let prefix = "\(listName)["
        fieldErrors = fieldErrors.filter { $0.key != listName && !$0.key.hasPrefix(prefix) }
        numberText = Self.shiftedNumberText(numberText, list: listName, removing: index)
        storeObjectList(field, rows)
    }

    /// Takes the list out of the settings, so the schema's default rows apply again.
    func restoreObjectListDefaults(_ listName: String) {
        guard let field = objectListField(listName) else { return }
        entryKeys[listName] = (field.default?.array ?? []).map { _ in nextLocalEntryKey() }
        fieldErrors = fieldErrors.filter { $0.key != listName && !$0.key.hasPrefix("\(listName)[") }
        numberText = numberText.filter { !$0.key.hasPrefix("\(listName)[") }
        draft = Self.setting(draft, [listName][...], nil)
    }

    // MARK: Linked model and effort fields (#26266)

    /// Reads a list: the computer's launcher's when the form names a computer, else the launcher provider's.
    nonisolated static func readModelCatalog(_ api: APIClient, _ ref: ExtensionModelCatalogRef) async throws -> LauncherModels? {
        if ref.machine.isEmpty { return try await api.providerModels("launcher.\(ref.launcher)") }
        return try await api.launcherModels(machine: ref.machine, launcher: ref.launcher)
    }

    private var modelCatalogLoader: ExtensionModelCatalogs.Loader? {
        guard let api else { return nil }
        return { ref in try await ExtensionModel.readModelCatalog(api, ref) }
    }

    /// The lists the form's model fields read now: the page reads them again when this changes.
    var modelCatalogRefs: [ExtensionModelCatalogRef] {
        ExtensionModelFields.referencedCatalogs(fields: detail?.form ?? [], config: draft)
    }

    func loadModelCatalogs() async {
        guard let load = modelCatalogLoader else { return }
        await modelCatalogs.ensureAll(modelCatalogRefs, load: load)
    }

    /// Picks a model (nil: the launcher's default); the effort fields that follow it lose a level it doesn't take.
    func pickModel(_ model: String?, at path: [String], scopeFields: [ExtensionField]) {
        guard let name = path.last, let field = scopeFields.first(where: { $0.name == name }) else {
            set(model.map(JSONValue.string), at: path)
            return
        }
        let row = scope(of: path)
        let ref = ExtensionModelFields.catalogRef(model: field, in: row, fields: scopeFields)
        var updates: [String: JSONValue?] = [name: model.map(JSONValue.string)]
        for clear in ExtensionModelFields.clearsAfterModelChange(fields: scopeFields, row: row, modelField: name, launcher: ref?.launcher ?? "",
                                                                 newModel: model ?? "", catalog: modelCatalogs.entry(ref)?.catalog) {
            updates.updateValue(nil, forKey: clear)
        }
        set(updates, in: Array(path.dropLast()))
    }

    /// The clear a launcher edit left waiting for that launcher's list (the latest one), for tests to await.
    @ObservationIgnored private(set) var launcherCascade: Task<Void, Never>?

    /// Every launcher edit, picked from the hub's list or typed while that list is not in (nil: none), sets the launcher
    /// now and clears what follows it and no longer applies (`ExtensionModelFields.launcherEdit`): at once when its list
    /// is in or no launcher is left, else once the list has been read, if the row still names that launcher then.
    @discardableResult
    func editLauncher(_ launcher: String?, at path: [String], scopeFields: [ExtensionField]) -> Task<Void, Never>? {
        guard let name = path.last else { return nil }
        let parent = Array(path.dropLast())
        let edit = ExtensionModelFields.launcherEdit(launcher, field: name, row: scope(of: path), fields: scopeFields) {
            self.modelCatalogs.entry($0)?.catalog
        }
        guard !edit.updates.isEmpty else { return nil }
        set(edit.updates, in: parent)
        guard let ref = edit.pending, let load = modelCatalogLoader else { return nil }
        let cascade = Task { [weak self] in
            guard let self else { return }
            await self.modelCatalogs.ensure(ref, load: load)
            let row = self.scope(of: path)
            guard ExtensionModelFields.text(row, name) == ref.launcher, let catalog = self.modelCatalogs.entry(ref)?.catalog else { return }
            let clears = ExtensionModelFields.clearsAfterLauncherChange(fields: scopeFields, row: row, launcherField: name,
                                                                        newLauncher: ref.launcher, catalog: catalog)
            guard !clears.isEmpty else { return }
            self.set(Dictionary(uniqueKeysWithValues: clears.map { ($0, JSONValue?.none) }), in: parent)
        }
        launcherCascade = cascade
        return cascade
    }

    private nonisolated static func setting(_ obj: [String: JSONValue], _ path: ArraySlice<String>, _ value: JSONValue?) -> [String: JSONValue] {
        settingValue(.object(obj), path, value)?.object ?? [:]
    }

    private nonisolated static func settingValue(_ current: JSONValue?, _ path: ArraySlice<String>, _ value: JSONValue?) -> JSONValue? {
        guard let key = path.first else { return value }
        let rest = path.dropFirst()
        if case .array(var list)? = current {
            guard isArrayIndex(key), let index = Int(key), list.indices.contains(index) else { return current }
            let next = rest.isEmpty ? value : settingValue(list[index], rest, value)
            if let next { list[index] = next } else { list.remove(at: index) }
            return .array(list)
        }
        var dict = current?.object ?? [:]
        if rest.isEmpty {
            dict[key] = value
            return .object(dict)
        }
        let next = settingValue(dict[key], rest, value)
        if let next, next != .object([:]) {
            dict[key] = next
        } else {
            dict[key] = nil
        }
        return .object(dict)
    }

    /// Without empty strings and lists the user cleared: "not set" (the schema's default applies), inside groups and
    /// list rows too (the web's `compact`). A list named in `requiredEntryLists` (`keptEmptyLists`) is the exception:
    /// its explicit `[]` is a present, valid value the hub must receive.
    nonisolated static func compact(_ obj: [String: JSONValue], requiredEntryLists: Set<String> = []) -> [String: JSONValue] {
        var out: [String: JSONValue] = [:]
        for (key, value) in obj {
            switch value {
            case .null:
                continue
            case .string(let s) where s.isEmpty:
                continue
            case .array(let a) where a.isEmpty && !requiredEntryLists.contains(key):
                continue
            case .array(let a):
                // A list's rows go without their unset members too, as the web sends them (an empty linked field
                // would be refused by the hub's format check).
                out[key] = .array(a.map { item in item.object.map { .object(compact($0)) } ?? item })
            case .object(let o):
                let inner = compact(o)
                if !inner.isEmpty { out[key] = .object(inner) }
            default:
                out[key] = value
            }
        }
        return out
    }

    /// The error of a field (the hub's, or a number that does not read as one).
    func fieldError(_ path: [String]) -> String? {
        let key = Self.fieldPath(path)
        return fieldErrors[key] ?? numberProblems[key]
    }
}
