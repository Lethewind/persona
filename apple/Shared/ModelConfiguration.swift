import Foundation
import PersonaWire

/// The hub owns the purpose catalog and inheritance; clients edit only supported fields.
nonisolated struct ModelBinding: Codable, Hashable, Sendable {
    var provider: String?
    var model: String?
    var effort: String?
    /// The main conversation's runtime (`cli` | `agentsdk`, #2455); only Main Chat has it (`ModelPurpose.runtimes`).
    var runtime: String? = nil
    /// A launcher's saved permission override; nil follows the purpose's ordinary inheritance, except the Inbox's safe default.
    var permissionMode: String? = nil
    var orchestrator: OrchestratorConfig? = nil

    var isEmpty: Bool {
        provider == nil && model == nil && effort == nil && (orchestrator?.isEmpty ?? true)
            && runtime == nil && permissionMode == nil
    }
    enum CodingKeys: String, CodingKey {
        case provider, model, effort, orchestrator, runtime
        case permissionMode = "permission_mode"
    }
}

/// Concrete resolved provider, model, thinking effort, origin, and local config notice from the hub.
nonisolated struct ResolvedBinding: Codable, Hashable, Sendable {
    var provider: String?
    var providerName: String?
    var model: String?
    var modelName: String?
    var effort: String?
    var orchestrator: OrchestratorConfig? = nil
    var originKind: String?
    var originLabel: String?
    var originFile: String?
    var jumpTarget: String?
    var warning: String?
    var warningTarget: String?
    var ignoredModel: String?
    var suggestedModel: String?
    var modelEfforts: [String]?

    enum CodingKeys: String, CodingKey {
        case provider, model, effort, orchestrator, warning
        case providerName = "provider_name"
        case modelName = "model_name"
        case originKind = "origin_kind"
        case originLabel = "origin_label"
        case originFile = "origin_file"
        case jumpTarget = "jump_target"
        case warningTarget = "warning_target"
        case ignoredModel = "ignored_model"
        case suggestedModel = "suggested_model"
        case modelEfforts = "model_efforts"
    }
}

nonisolated struct ResolvedPermission: Codable, Hashable, Sendable {
    var mode: String?
    var sourceKind: String
    var sourceLabel: String
    var sourcePurposeID: String?
    var parentBroken: Bool?
    var brokenParentID: String?
    var brokenParentName: String?
    var implicitBypass: Bool?
    var fallbackMode: String?
    var fallbackSourceKind: String?
    var fallbackSourceLabel: String?
    var fallbackImplicitBypass: Bool?

    enum CodingKeys: String, CodingKey {
        case mode
        case sourceKind = "source_kind"
        case sourceLabel = "source_label"
        case sourcePurposeID = "source_purpose_id"
        case parentBroken = "parent_broken"
        case brokenParentID = "broken_parent_id"
        case brokenParentName = "broken_parent_name"
        case implicitBypass = "implicit_bypass"
        case fallbackMode = "fallback_mode"
        case fallbackSourceKind = "fallback_source_kind"
        case fallbackSourceLabel = "fallback_source_label"
        case fallbackImplicitBypass = "fallback_implicit_bypass"
    }
}

nonisolated struct ModelUse: Codable, Hashable, Sendable {
    var name: String
}

nonisolated struct ModelPurpose: Codable, Hashable, Identifiable, Sendable {
    var id: String
    var categoryID: String?
    var uses: [ModelUse]?
    var name: String
    var group: String
    var kind: String
    var parent: String?
    var machineID: String?
    var override: ModelBinding
    var effective: ModelBinding
    var effectiveResolved: ResolvedBinding? = nil
    var effectivePermission: ResolvedPermission? = nil
    var revision: Int
    var inheritedFrom: String?
    var status: String?
    /// Set while the hub holds this use's connection; `status` then says the same in words.
    var limit: ModelLimit?
    var fields: [String]?
    var providerIDs: [String]?
    /// The runtimes Main Chat can run on (`cli`, `agentsdk`); nil for every other use and on an older hub.
    var runtimes: [String]?
    /// What the use is for, in a sentence in the request's language (#5086, #5806): wording only. Every built-in use
    /// has one; a task's, an extension's and a voice plugin's have none, and a hub from before sends none.
    var description: String?
    /// A detailed extension purpose may expose the hub's ordered candidate policy.
    var candidates: ExtensionModelCandidates?

    var isExtensionPurpose: Bool { id.hasPrefix("extension.") && kind == "api" }
    var extensionCandidates: ExtensionModelCandidates? { isExtensionPurpose && hasWritableFields ? candidates : nil }

    enum CodingKeys: String, CodingKey {
        case id, name, group, kind, parent, override, effective, revision, status, limit, fields, uses, runtimes, description, candidates
        case categoryID = "category_id"
        case effectiveResolved = "effective_resolved"
        case effectivePermission = "effective_permission"
        case machineID = "machine_id", inheritedFrom = "inherited_from", providerIDs = "provider_ids"
    }

    func supports(_ field: String) -> Bool { (fields ?? ["provider", "model"]).contains(field) }

    /// The sentence to draw under the name; nil when the hub sent none or only blanks.
    var purposeNote: String? {
        guard let text = description?.trimmingCharacters(in: .whitespacesAndNewlines), !text.isEmpty else { return nil }
        return text
    }

    /// Explicit capabilities allow a child to own a binding without pretending to be a category.
    var hasWritableFields: Bool {
        fields?.contains(where: { ["provider", "model", "effort", "orchestrator", "runtime", "permission_mode"].contains($0) }) == true
    }
}

nonisolated struct ExtensionModelCandidates: Codable, Hashable, Sendable {
    struct Entry: Codable, Hashable {
        var model: String
        var provider: String?
        var providerName: String?
        var available: Bool
        var problem: String?
        /// The saved model before resolving the provider default. Older hubs only send the resolved model.
        var configuredModel: String?
        enum CodingKeys: String, CodingKey {
            case model, provider, available, problem
            case providerName = "provider_name", configuredModel = "configured_model"
        }
    }

    struct Request: Codable, Hashable, Identifiable {
        var models: [Entry]
        var id: [String] { models.map(\.model) }
        var lastUsed: Date
        enum CodingKeys: String, CodingKey { case models, lastUsed = "last_used" }
    }

    var mode: String
    var custom: [Entry]
    var requested: [Request]
    var modes: [String]
    var most: Int
    var directProviderIDs: [String]?
    enum CodingKeys: String, CodingKey { case mode, custom, requested, modes, most, directProviderIDs = "direct_provider_ids" }

    var selection: ModelCandidateSelection {
        .init(mode: mode, custom: mode == "custom" ? custom.map {
            .init(provider: $0.provider ?? "", model: $0.configuredModel ?? $0.model)
        } : [])
    }
}

nonisolated struct ModelCandidateSelection: Equatable, Sendable, Encodable {
    struct Choice: Hashable, Sendable, Encodable {
        var provider: String
        var model: String
    }
    var mode: String
    var custom: [Choice]
    var hasDuplicates: Bool { Set(custom).count != custom.count }
    enum CodingKeys: String, CodingKey { case mode, custom }
    func encode(to encoder: any Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(mode, forKey: .mode)
        if mode == "custom" { try container.encode(custom, forKey: .custom) }
    }
}

/// The hub stopped calling a connection after the upstream said its quota is used up or it is busy, until `until`
/// (docs/assistant/model-config.md「Upstream rate limits」).
nonisolated struct ModelLimit: Codable, Hashable, Sendable {
    var reason: String // quota | busy
    var until: Date

    /// The hub's wording, counted from `now`: 「额度用完，23 分钟后重试」.
    func text(now: Date = .now) -> String {
        let what = reason == "quota" ? String(localized: "Quota used up") : String(localized: "Concurrency limit reached")
        let left = until.timeIntervalSince(now)
        if left <= 0 { return String(localized: "\(what). Try again later.") }
        if left < 60 { return String(localized: "\(what). Try again in \(Int(left.rounded(.up))) seconds.") }
        return String(localized: "\(what). Try again in \(Int((left / 60).rounded(.up))) minutes.")
    }
}

nonisolated struct ModelAvailableModel: Codable, Hashable, Identifiable, Sendable {
    var id: String
    var name: String?
}

nonisolated struct ModelProvider: Codable, Hashable, Identifiable, Sendable {
    var id: String
    var name: String
    var kind: String
    var api: String?
    var model: String?
    var machines: [String]?
    var hidden: Bool?
    var hasKey: Bool?
    var models: [ModelAvailableModel]?
    /// The runtime behind a launcher provider, and its explicit non-standard permission-mode list when it has one.
    var agent: String? = nil
    var permissionModes: [String]? = nil
    var source: String? = nil

    enum CodingKeys: String, CodingKey {
        case id, name, kind, api, model, machines, hidden, models, agent, source
        case hasKey = "has_key"
        case permissionModes = "permission_modes"
    }
}

nonisolated struct ModelConfiguration: Decodable, Sendable {
    var purposes: [ModelPurpose]
    var providers: [ModelProvider]
    /// Present when requested with `?view=inheritance` from a Manager that supports inheritance/switch-all metadata.
    var overridesRevision: String? = nil
    /// Present and true when the Hub and selected Manager support Switch all models (`model-switch-all`).
    var switchAll: Bool? = nil
    var defaultPermissionMode: String? = nil

    enum CodingKeys: String, CodingKey {
        case purposes, providers
        case overridesRevision = "overrides_revision"
        case switchAll = "switch_all"
        case defaultPermissionMode = "default_permission_mode"
    }
}

nonisolated struct ModelPurposeDetail: Decodable, Sendable {
    var purpose: ModelPurpose
    var providers: [ModelProvider]
    var defaultPermissionMode: String? = nil

    enum CodingKeys: String, CodingKey {
        case purpose, providers
        case defaultPermissionMode = "default_permission_mode"
    }
}

/// Missing fields are unchanged; explicit null removes an override. Never send unsupported fields.
nonisolated struct ModelConfigurationPatch: Encodable, Sendable {
    var revision: Int
    var binding: ModelBinding
    var fields: [String]

    var candidates: ModelCandidateSelection? = nil
    var includeOrchestrator: Bool = false
    enum CodingKeys: String, CodingKey { case revision, provider, model, effort, orchestrator, runtime, candidates
        case permissionMode = "permission_mode"
    }

    func encode(to encoder: any Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(revision, forKey: .revision)
        if let candidates {
            if candidates.mode == "extension" { try c.encodeNil(forKey: .candidates) }
            else { try c.encode(candidates, forKey: .candidates) }
        }
        for (field, value, key) in [("provider", binding.provider, CodingKeys.provider),
                                    ("model", binding.model, CodingKeys.model), ("effort", binding.effort, CodingKeys.effort),
                                    ("runtime", binding.runtime, CodingKeys.runtime),
                                    ("permission_mode", binding.permissionMode, CodingKeys.permissionMode)] where fields.contains(field) {
            if let value { try c.encode(value, forKey: key) } else { try c.encodeNil(forKey: key) }
        }
        if let normalized = binding.orchestrator?.normalized() {
            try c.encode(normalized, forKey: .orchestrator)
        } else if includeOrchestrator {
            try c.encodeNil(forKey: .orchestrator)
        }
    }
}

/// Main Chat's How It Runs (#2455): how its Claude runs.
nonisolated enum AssistantRuntime {
    static let cli = "cli"
    static let agentSDK = "agentsdk"

    static func title(_ id: String) -> String {
        switch id {
        case cli: "Claude Code CLI"
        case agentSDK: "Agent SDK"
        default: id
        }
    }

    /// What an assistant conversation runs on, for its status: 「已退回 CLI：找不到 Node.js 22+」 when the node could not
    /// run the Agent SDK, 「Agent SDK」 while it does; nil on the CLI as set (nothing to say).
    static func status(runtime: String?, fallback: String?) -> String? {
        if let f = fallback?.trimmingCharacters(in: .whitespaces), !f.isEmpty { return String(localized: "Fell back to CLI: \(f)") }
        return runtime == agentSDK ? title(agentSDK) : nil
    }
}

extension APIClient {
    func modelConfiguration(view: String? = nil) async throws -> ModelConfiguration {
        if let view, !view.isEmpty {
            return try await get("/api/v1/model-config", query: ["view": view])
        }
        return try await get("/api/v1/model-config")
    }

    func modelPurpose(_ id: String) async throws -> ModelPurposeDetail {
        try await get(Self.modelPurposePath(id))
    }

    func saveModelPurpose(_ id: String, patch: ModelConfigurationPatch) async throws -> ModelPurposeDetail {
        let data = try await request("PATCH", Self.modelPurposePath(id), body: patch)
        return try JSON.decoder.decode(ModelPurposeDetail.self, from: data)
    }

    func modelSwitchSources() async throws -> ModelSwitchSources {
        try await get("/api/v1/model-config/switch-sources")
    }

    func switchAllModels(_ body: ModelSwitchAllRequest) async throws -> ModelSwitchAllResult {
        try await post("/api/v1/model-config/switch-all", body: body)
    }

    func restoreModelOverrides(_ receipt: ModelOverrideUndoReceipt) async throws -> ModelOverrideRestoreResult {
        try await post("/api/v1/model-config/overrides/restore", body: ModelOverrideRestoreRequest(undoReceipt: receipt))
    }

    func modelDirectionPins() async throws -> ModelDirectionPins {
        try await get("/api/v1/model-config/direction-pins")
    }

    func putModelDirectionPin(_ direction: String, body: ModelDirectionPinRequest) async throws -> ModelDirectionPin {
        let data = try await request("PUT", Self.modelDirectionPinPath(direction), body: body)
        return try JSON.decoder.decode(ModelDirectionPin.self, from: data)
    }

    func deleteModelDirectionPin(_ direction: String) async throws {
        try await delete(Self.modelDirectionPinPath(direction))
    }

    func modelConversationPicks() async throws -> ModelConversationPicks {
        try await get("/api/v1/model-config/conversation-picks")
    }

    /// Reads `/api/v1/assistant/segments` to know whether cross-agent handoffs can take effect.
    /// An unreadable or older-hub answer defaults to `true` so no false warning is shown.
    func assistantSegmentsEnabled() async -> Bool {
        struct Reply: Decodable { var enabled: Bool? }
        do {
            let reply: Reply = try await get("/api/v1/assistant/segments")
            return reply.enabled != false
        } catch {
            return true
        }
    }

    private static func modelPurposePath(_ id: String) -> String {
        let encoded = id.addingPercentEncoding(withAllowedCharacters: .alphanumerics.union(CharacterSet(charactersIn: "-_."))) ?? id
        return "/api/v1/model-config/purposes/\(encoded)"
    }

    private static func modelDirectionPinPath(_ direction: String) -> String {
        let encoded = direction.addingPercentEncoding(withAllowedCharacters: .alphanumerics.union(CharacterSet(charactersIn: "-_."))) ?? direction
        return "/api/v1/model-config/direction-pins/\(encoded)"
    }
}
