/// The scope each Apple host uses when evaluating accepted placements.
public enum AppleUIPlacementScope: String, CaseIterable, Sendable {
    case iPhone = "ios:compact"
    case iPad = "ios:regular"
    case mac = "macos:regular"

    private var host: String {
        switch self {
        case .iPhone, .iPad: "ios"
        case .mac: "macos"
        }
    }

    fileprivate var layers: [UIPlacementScope] {
        [UIPlacementScope("global"), UIPlacementScope(self == .iPhone ? "compact" : "regular"), UIPlacementScope(rawValue)]
    }

    fileprivate func implements(_ entry: UIPlacementEntry) -> Bool {
        entry.binding?.hosts.contains(host) == true
    }

    fileprivate func buckets(_ sheet: [UIPlacementBucket], in region: UIPlacementRegionID) -> [UIPlacementBucket] {
        layers.compactMap { layer in sheet.first { $0.scope == layer && $0.regionId == region } }
    }
}

/// What the native host has registered for a region. Open IDs on the wire cannot create native controls.
public struct UIPlacementRegion: Sendable {
    public let id: UIPlacementRegionID
    public let entries: Set<UIPlacementID>
    public let variants: Set<UIPlacementVariantID>
    let entryVariants: [UIPlacementID: Set<UIPlacementEntryVariantID>]
    let defaultOrder: [UIPlacementID]
    let protectedEntries: Set<UIPlacementID>
    private let acceptsEntry: @Sendable (UIPlacementID) -> Bool

    public init(id: UIPlacementRegionID, entries: Set<UIPlacementID>, variants: Set<UIPlacementVariantID> = [],
                entryVariants: [UIPlacementID: Set<UIPlacementEntryVariantID>] = [:]) {
        self.id = id
        self.entries = entries
        self.variants = variants
        self.entryVariants = entryVariants
        defaultOrder = []
        protectedEntries = []
        acceptsEntry = { entries.contains($0) }
    }

    public init(id: UIPlacementRegionID, defaultOrder: [UIPlacementID], protectedEntries: Set<UIPlacementID>) {
        self.id = id
        self.defaultOrder = defaultOrder
        self.protectedEntries = protectedEntries
        let entries = Set(defaultOrder)
        self.entries = entries
        variants = []
        entryVariants = [:]
        acceptsEntry = { entries.contains($0) }
    }

    init(id: UIPlacementRegionID, acceptsEntry: @escaping @Sendable (UIPlacementID) -> Bool) {
        self.id = id
        entries = []
        variants = []
        entryVariants = [:]
        defaultOrder = []
        protectedEntries = []
        self.acceptsEntry = acceptsEntry
    }

    func contains(_ id: UIPlacementID) -> Bool { acceptsEntry(id) }
}

/// A host's projection of one region. The accepted sheets determine placement. The recommendation only
/// supplies current availability, so a new entry, host binding or default cannot change a frozen layout.
public struct UIPlacementProjection: Equatable, Sendable {
    public struct Entry: Equatable, Sendable {
        public let id: UIPlacementID
        public let visibility: UIPlacementVisibility
        public let group: String?
        public let slot: UIPlacementSlotID?
        public let variant: UIPlacementEntryVariantID?
        public let deviceVisibility: UIPlacementVisibility?
    }

    public let entries: [Entry]
    /// Exact-scope declarations also cover recommended entries awaiting adoption.
    public let entryChoices: [UIPlacementEntryChoices]
    public let pinnedDeviceEntries: [UIPlacementID]
    public let limit: Int?
    public let variant: UIPlacementVariantID?

    public func visibility(of id: UIPlacementID) -> UIPlacementVisibility? {
        entries.first { $0.id == id }?.visibility
    }

    /// The explicit visibility choice written for this device scope.
    public func deviceVisibility(of id: UIPlacementID) -> UIPlacementVisibility? {
        entries.first { $0.id == id }?.deviceVisibility
    }

    public init(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
                scope: AppleUIPlacementScope, region: UIPlacementRegion, entryPresentation: Bool = true) {
        entryChoices = entryPresentation ? (recommendation.entryChoices ?? []).filter {
            $0.scope.rawValue == scope.rawValue && $0.regionId == region.id
        } : []
        let overrides = scope.buckets(layout.overrides, in: region.id)
        let accepted = scope.buckets(layout.baseline, in: region.id) + overrides
        let local = Self.combine(overrides.filter { $0.scope.rawValue == scope.rawValue })
        let available = Set(Self.combine(scope.buckets(recommendation.baseline, in: region.id)).filter(scope.implements).map(\.id))
        entries = Self.combine(accepted).compactMap { entry in
            guard region.contains(entry.id), available.contains(entry.id), scope.implements(entry),
                  let visibility = entry.visibility else { return nil }
            if case .unknown = visibility { return nil }
            let deviceVisibility = local.first { $0.id == entry.id }?.visibility
            return Entry(id: entry.id, visibility: region.protectedEntries.contains(entry.id) ? .pinned : visibility,
                         group: entry.binding?.group, slot: entryPresentation ? entry.slot : nil,
                         variant: entryPresentation ? entry.variant : nil, deviceVisibility: deviceVisibility)
        }
        pinnedDeviceEntries = entries.compactMap { $0.deviceVisibility == .pinned ? $0.id : nil }
        limit = accepted.reversed().lazy.compactMap(\.limit).first
        variant = accepted.reversed().lazy.compactMap(\.variant).first(where: region.variants.contains)
    }

    struct EditEntry: Equatable, Sendable {
        let requiresAdoption: Bool
        let requiresOrderAdoption: Bool
        let hasOverride: Bool
        let hasOrderOverride: Bool
        let visibilities: [UIPlacementVisibility]
        let variants: [UIPlacementEntryVariantID]
        let hasVariantOverride: Bool
    }

    func editEntries(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
                     scope: AppleUIPlacementScope, region: UIPlacementRegion) -> [UIPlacementID: EditEntry] {
        let overrides = scope.buckets(layout.overrides, in: region.id)
        let effective = Self.combine(scope.buckets(layout.baseline, in: region.id) + overrides)
        let accepted = Set(effective.filter(scope.implements).map(\.id))
        let named = Set(effective.map(\.id))
        let local = overrides.first { $0.scope.rawValue == scope.rawValue }
        let available = Self.combine(scope.buckets(recommendation.baseline, in: region.id))
        var entries: [UIPlacementID: EditEntry] = [:]
        for entry in available where region.contains(entry.id) && scope.implements(entry) {
            let device = local?.entries?.first { $0.id == entry.id }
            if case .unknown? = device?.visibility { continue }
            let requiresAdoption = !accepted.contains(entry.id)
            if requiresAdoption && recommendation.digest.isEmpty { continue }
            let supported = region.entryVariants[entry.id] ?? []
            let choices = entryChoices.first { $0.id == entry.id }
            let variants = choices?.variants?.filter(supported.contains) ?? []
            let visibilities = choices?.visibilities?.filter(UIPlacementVisibility.all.contains) ?? UIPlacementVisibility.all
            entries[entry.id] = EditEntry(requiresAdoption: requiresAdoption,
                                         requiresOrderAdoption: !named.contains(entry.id),
                                         hasOverride: device?.visibility != nil,
                                         hasOrderOverride: !region.defaultOrder.isEmpty && local?.order?.contains(entry.id) == true,
                                         visibilities: visibilities, variants: variants, hasVariantOverride: device?.variant.map(variants.contains) == true)
        }
        return entries
    }

    /// Match the shared placement spec: merge leaves, then permute only positions occupied by each order's IDs.
    /// Order-only members can be named before the narrower layer that supplies their binding.
    fileprivate static func combine(_ layers: [UIPlacementBucket]) -> [UIPlacementEntry] {
        var byID: [UIPlacementID: UIPlacementEntry] = [:]
        var order: [UIPlacementID] = []
        for layer in layers {
            for entry in layer.entries ?? [] {
                if byID[entry.id] == nil { order.append(entry.id) }
                var value = byID[entry.id] ?? UIPlacementEntry(id: entry.id)
                if let binding = entry.binding { value.binding = binding }
                if let visibility = entry.visibility { value.visibility = visibility }
                if let slot = entry.slot { value.slot = slot }
                if let variant = entry.variant { value.variant = variant }
                byID[entry.id] = value
            }
        }
        for layer in layers {
            for id in layer.order ?? [] where byID[id] == nil {
                order.append(id)
                byID[id] = UIPlacementEntry(id: id)
            }
        }
        for layer in layers {
            guard let ranked = layer.order, !ranked.isEmpty else { continue }
            var members = Set<UIPlacementID>()
            var reordered = ranked.filter { members.insert($0).inserted }.makeIterator()
            for i in order.indices where members.contains(order[i]) {
                if let id = reordered.next() { order[i] = id }
            }
        }
        return order.compactMap { byID[$0] }
    }
}

public extension UIPlacementPresetID {
    /// The first built-in curated layout preset (`compact_focus`), matching the Hub's `CompactFocusPresetID`.
    static let compactFocus = UIPlacementPresetID("compact_focus")
}

/// One real leaf difference between the current effective layout and a server-advertised preset.
public struct UIPlacementPresetChange: Equatable, Hashable, Sendable {
    public let regionId: UIPlacementRegionID
    /// Set for an entry leaf; nil for a region leaf such as `limit`.
    public let entryId: UIPlacementID?
    public let leaf: UIPlacementLeaf
    /// `global` for the product-wide `core/message.background-activity` switch; the client scope otherwise.
    public let targetScope: UIPlacementScope
    public let isGlobalProductSwitch: Bool
    public let currentVisibility: UIPlacementVisibility?
    public let targetVisibility: UIPlacementVisibility?
    public let currentLimit: Int?
    public let targetLimit: Int?
    /// True when the user already has an explicit override (exact or ancestor) for this leaf at `targetScope`.
    public let overwritesUserOverride: Bool
    /// True when the entry is not yet adopted in this scope and needs a binding confirmation in the same batch.
    public let requiresBindingAdoption: Bool

    public init(regionId: UIPlacementRegionID, entryId: UIPlacementID? = nil, leaf: UIPlacementLeaf,
                targetScope: UIPlacementScope, isGlobalProductSwitch: Bool = false,
                currentVisibility: UIPlacementVisibility? = nil, targetVisibility: UIPlacementVisibility? = nil,
                currentLimit: Int? = nil, targetLimit: Int? = nil,
                overwritesUserOverride: Bool = false, requiresBindingAdoption: Bool = false) {
        self.regionId = regionId
        self.entryId = entryId
        self.leaf = leaf
        self.targetScope = targetScope
        self.isGlobalProductSwitch = isGlobalProductSwitch
        self.currentVisibility = currentVisibility
        self.targetVisibility = targetVisibility
        self.currentLimit = currentLimit
        self.targetLimit = targetLimit
        self.overwritesUserOverride = overwritesUserOverride
        self.requiresBindingAdoption = requiresBindingAdoption
    }
}

/// The real leaf diff and single atomic PATCH operations for applying a server-advertised preset in one client scope.
public struct UIPlacementPresetPlan: Equatable, Sendable {
    /// False when no snapshot exists, the Hub is older and omits `presets`, or the requested preset ID is absent.
    public let available: Bool
    public let presetId: UIPlacementPresetID
    public let scope: UIPlacementScope
    public let revision: UIPlacementRevision
    public let changes: [UIPlacementPresetChange]
    /// One `adopt_recommendation` confirmation first when needed, then the leaf writes. Empty when already matching.
    public let operations: [UIPlacementOp]
    public let overrideCount: Int
    public let globalChangeCount: Int

    public init(available: Bool, presetId: UIPlacementPresetID, scope: UIPlacementScope,
                revision: UIPlacementRevision, changes: [UIPlacementPresetChange] = [],
                operations: [UIPlacementOp] = [], overrideCount: Int = 0, globalChangeCount: Int = 0) {
        self.available = available
        self.presetId = presetId
        self.scope = scope
        self.revision = revision
        self.changes = changes
        self.operations = operations
        self.overrideCount = overrideCount
        self.globalChangeCount = globalChangeCount
    }
}

/// One comparable leaf value in a recommendation update diff. A `nil` current value means the entry is not
/// adopted (`binding`), the region has no limit (`limit`), or the native default applies (other leaves).
public enum UIPlacementRecommendationValue: Equatable, Hashable, Sendable {
    case visibility(UIPlacementVisibility)
    case slot(UIPlacementSlotID)
    case entryVariant(UIPlacementEntryVariantID)
    /// 1-based position among the region's accepted entries.
    case order(Int)
    case limit(Int)
    case variant(UIPlacementVariantID)
    case indent(UIPlacementIndent)
}

/// One real leaf difference between the current effective layout and the server recommendation in one Apple scope.
public struct UIPlacementRecommendationChange: Equatable, Hashable, Sendable, Identifiable {
    public let regionId: UIPlacementRegionID
    /// Set for an entry leaf; nil for a region leaf such as `limit`.
    public let entryId: UIPlacementID?
    public let leaf: UIPlacementLeaf
    /// The Apple client scope every confirmation and override clear targets.
    public let targetScope: UIPlacementScope
    public let confirmations: [UIPlacementConfirmation]
    public let currentValue: UIPlacementRecommendationValue?
    public let recommendedValue: UIPlacementRecommendationValue
    /// True when adopting this change replaces an explicit override the person wrote in this scope.
    public let overwritesUserOverride: Bool

    /// Default selection keeps the person's customization unless they explicitly opt in.
    public var defaultSelected: Bool { !overwritesUserOverride }
    public var id: String { "\(regionId.rawValue):\(entryId?.rawValue ?? ""):\(leaf.rawValue)" }

    public init(regionId: UIPlacementRegionID, entryId: UIPlacementID? = nil, leaf: UIPlacementLeaf,
                targetScope: UIPlacementScope, confirmations: [UIPlacementConfirmation],
                currentValue: UIPlacementRecommendationValue? = nil,
                recommendedValue: UIPlacementRecommendationValue,
                overwritesUserOverride: Bool = false) {
        self.regionId = regionId
        self.entryId = entryId
        self.leaf = leaf
        self.targetScope = targetScope
        self.confirmations = confirmations
        self.currentValue = currentValue
        self.recommendedValue = recommendedValue
        self.overwritesUserOverride = overwritesUserOverride
    }
}

/// The recommendation diff for one managed region, in registration order.
public struct UIPlacementRecommendationRegion: Equatable, Sendable, Identifiable {
    public let regionId: UIPlacementRegionID
    public let changes: [UIPlacementRecommendationChange]
    /// Changes checked by default: the ones that do not replace a user override.
    public let safeChanges: [UIPlacementRecommendationChange]
    /// Changes that replace a user override; unchecked until the person opts in.
    public let overrideChanges: [UIPlacementRecommendationChange]

    public var id: UIPlacementRegionID { regionId }

    public init(regionId: UIPlacementRegionID, changes: [UIPlacementRecommendationChange]) {
        self.regionId = regionId
        self.changes = changes
        safeChanges = changes.filter { !$0.overwritesUserOverride }
        overrideChanges = changes.filter(\.overwritesUserOverride)
    }
}

/// The real leaf diff and single atomic adoption batch for the whole Apple layout in one client scope.
public struct UIPlacementRecommendationPlan: Equatable, Sendable {
    /// False when no snapshot exists, the Hub omitted the recommendation digest, or the scope is unknown.
    public let available: Bool
    public let scope: UIPlacementScope
    public let revision: UIPlacementRevision
    public let recommendationDigest: String
    /// Non-empty groups in the order the client registers its regions.
    public let regions: [UIPlacementRecommendationRegion]
    /// All changes flattened in region order.
    public let changes: [UIPlacementRecommendationChange]
    /// Selection keys checked by default: every change that does not overwrite a user override.
    public let defaultSelection: Set<String>
    public let safeCount: Int
    public let overrideCount: Int

    private static let maxOperations = 64
    private static let maxConfirmedLeaves = 256

    public init(available: Bool, scope: UIPlacementScope, revision: UIPlacementRevision,
                recommendationDigest: String = "", regions: [UIPlacementRecommendationRegion] = []) {
        let filled = regions.filter { !$0.changes.isEmpty }
        let all = filled.flatMap(\.changes)
        let selection = Set(all.filter(\.defaultSelected).map(\.id))
        self.available = available
        self.scope = scope
        self.revision = revision
        self.recommendationDigest = recommendationDigest
        self.regions = filled
        changes = all
        defaultSelection = selection
        safeCount = all.count - all.filter(\.overwritesUserOverride).count
        overrideCount = all.count - safeCount
    }

    /// Build the single atomic batch for the selected changes: one `adopt_recommendation` carrying the previewed
    /// revision and digest, followed by a `clear_override` for each selected change that overwrites an explicit
    /// override (never for `binding`, which is not an override leaf). Returns `nil` when nothing is selected, the plan
    /// is unavailable, or the selection would exceed the protocol's 256-confirmation or 64-operation limits.
    public func operations(selecting keys: Set<String>) -> [UIPlacementOp]? {
        guard available else { return nil }
        let selected = changes.filter { keys.contains($0.id) }
        var confirmed: [UIPlacementConfirmation] = []
        var clears: [UIPlacementOp] = []
        for change in selected {
            confirmed.append(contentsOf: change.confirmations)
            if change.overwritesUserOverride, change.leaf != .binding, let target = change.confirmations.first?.target {
                clears.append(.clearOverride(UIPlacementClearOverride(target: target, leaf: change.leaf)))
            }
        }
        guard !confirmed.isEmpty, confirmed.count <= Self.maxConfirmedLeaves,
              1 + clears.count <= Self.maxOperations else { return nil }
        let adoption = UIPlacementAdoptRecommendation(
            revision: revision, recommendationDigest: recommendationDigest, confirmed: confirmed)
        return [.adoptRecommendation(adoption)] + clears
    }
}

public extension UIPlacementProjection {
    /// Product-wide switches that always write to `global` when applied by a preset (matches server `presets.go`).
    private static let presetGlobalEntryIDs: Set<UIPlacementID> = [UIPlacementID("core/message.background-activity")]

    private struct PresetEffectiveState {
        let entries: [UIPlacementEntry]
        let limit: Int?
    }

    private struct PresetRecommendationState {
        let defined: Bool
        let entries: [UIPlacementID: UIPlacementEntry]
        let choices: [UIPlacementID: UIPlacementEntryChoices]
    }

    /// Plan the real leaf diff and single atomic `UIPlacementPatch` operations for applying a server-advertised
    /// preset (default: `compact_focus`) in this Apple client's scope.
    ///
    /// Mirrors server `presets.go` and Web `planPresetApply`:
    /// - `core/message.background-activity` always writes to `global`; every other leaf writes to the client scope.
    ///   The product switch is judged by the client's full effective state; narrower visibility overrides that shadow
    ///   the global value are cleared in the same protected batch.
    /// - Entries not yet adopted in the target scope prepend one `adopt_recommendation` binding confirmation.
    /// - The plan is unavailable on older Hubs without `presets` or when the requested preset ID is absent.
    /// - Leaves that already match the current effective layout are omitted; an already matching layout is a no-op.
    static func planPresetApply(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
                                scope: AppleUIPlacementScope,
                                presetId: UIPlacementPresetID = .compactFocus) -> UIPlacementPresetPlan {
        let targetScope = UIPlacementScope(scope.rawValue)
        let unavailable = UIPlacementPresetPlan(available: false, presetId: presetId, scope: targetScope,
                                                revision: layout.revision)
        guard !presetId.rawValue.isEmpty,
              let preset = recommendation.presets?.first(where: { $0.id == presetId }),
              !scope.layers.isEmpty else { return unavailable }

        let global = UIPlacementScope("global")
        var changes: [UIPlacementPresetChange] = []
        var leafOps: [UIPlacementOp] = []
        var adoptionConfirmations: [UIPlacementConfirmation] = []

        for presetBucket in preset.overrides {
            let regionId = presetBucket.regionId

            // A region limit leaf always writes to the client scope.
            if let limit = presetBucket.limit {
                let rec = presetRecommendation(recommendation, scope: targetScope, regionId: regionId)
                if rec.defined {
                    let current = presetEffective(layout: layout, recommendation: recommendation,
                                                  scope: targetScope, regionId: regionId)
                    if current.limit != limit {
                        changes.append(UIPlacementPresetChange(
                            regionId: regionId, leaf: .limit, targetScope: targetScope,
                            currentLimit: current.limit, targetLimit: limit,
                            overwritesUserOverride: presetHasLimitOverride(layout, scope: targetScope, regionId: regionId)))
                        leafOps.append(.setLimit(UIPlacementSetLimit(
                            target: UIPlacementTarget(scope: targetScope, regionId: regionId), limit: limit)))
                    }
                }
            }

            // Entry visibility leaves: the global product switch stays global; all others write to the client scope.
            for presetEntry in presetBucket.entries ?? [] {
                guard let visibility = presetEntry.visibility,
                      UIPlacementVisibility.all.contains(visibility) else { continue }
                let isGlobalProductSwitch = presetGlobalEntryIDs.contains(presetEntry.id)
                let leafScope = isGlobalProductSwitch ? global : targetScope
                let rec = presetRecommendation(recommendation, scope: leafScope, regionId: regionId)
                guard rec.defined,
                      let recEntry = rec.entries[presetEntry.id],
                      let binding = recEntry.binding,
                      presetHostsMatchScope(targetScope, hosts: binding.hosts) else { continue }
                if let allowed = rec.choices[presetEntry.id]?.visibilities, !allowed.contains(visibility) { continue }

                if isGlobalProductSwitch {
                    // The global product switch can be shadowed by narrower scope overrides in the client's
                    // inheritance chain. Judge the change by the client's full effective state and clear every
                    // narrower visibility override in the same protected batch.
                    let targetCurrent = presetEffective(layout: layout, recommendation: recommendation,
                                                        scope: targetScope, regionId: regionId)
                    let curEntry = targetCurrent.entries.first { entry in
                        entry.id == presetEntry.id
                            && entry.binding.map { presetHostsMatchScope(targetScope, hosts: $0.hosts) } == true
                    }
                    let globalCurrent = presetEffective(layout: layout, recommendation: recommendation,
                                                        scope: global, regionId: regionId)
                    let globalVisibility = globalCurrent.entries.first { $0.id == presetEntry.id }?.visibility
                    // The global leaf write requires an accepted binding at the global scope itself; a binding
                    // that exists only in a narrower layer cannot authorize set_visibility on global.
                    let globalEntry = globalCurrent.entries.first { entry in
                        entry.id == presetEntry.id
                            && entry.binding.map { presetHostsMatchScope(targetScope, hosts: $0.hosts) } == true
                    }
                    let narrowOverrides = presetVisibilityOverrideScopes(
                        layout, scope: targetScope, regionId: regionId, entryId: presetEntry.id)
                    let currentVisibility = curEntry?.visibility
                    guard currentVisibility != visibility
                        || (globalVisibility != visibility && !narrowOverrides.isEmpty) else { continue }

                    let requiresBindingAdoption = globalEntry == nil
                    if requiresBindingAdoption {
                        adoptionConfirmations.append(UIPlacementConfirmation(
                            target: UIPlacementTarget(scope: leafScope, regionId: regionId, id: presetEntry.id),
                            leaf: .binding))
                    }
                    changes.append(UIPlacementPresetChange(
                        regionId: regionId, entryId: presetEntry.id, leaf: .visibility, targetScope: leafScope,
                        isGlobalProductSwitch: true,
                        currentVisibility: currentVisibility, targetVisibility: visibility,
                        overwritesUserOverride: presetHasVisibilityOverride(
                            layout, scope: targetScope, regionId: regionId, entryId: presetEntry.id),
                        requiresBindingAdoption: requiresBindingAdoption))
                    leafOps.append(.setVisibility(UIPlacementSetVisibility(
                        target: UIPlacementTarget(scope: global, regionId: regionId, id: presetEntry.id),
                        visibility: visibility)))
                    for narrow in narrowOverrides {
                        leafOps.append(.clearOverride(UIPlacementClearOverride(
                            target: UIPlacementTarget(scope: narrow, regionId: regionId, id: presetEntry.id),
                            leaf: .visibility)))
                    }
                    continue
                }

                let current = presetEffective(layout: layout, recommendation: recommendation,
                                              scope: leafScope, regionId: regionId)
                let curEntry = current.entries.first { entry in
                    entry.id == presetEntry.id
                        && entry.binding.map { presetHostsMatchScope(leafScope, hosts: $0.hosts) } == true
                }
                if let curEntry, curEntry.visibility == visibility { continue }
                let requiresBindingAdoption = curEntry == nil
                if requiresBindingAdoption {
                    adoptionConfirmations.append(UIPlacementConfirmation(
                        target: UIPlacementTarget(scope: leafScope, regionId: regionId, id: presetEntry.id),
                        leaf: .binding))
                }
                changes.append(UIPlacementPresetChange(
                    regionId: regionId, entryId: presetEntry.id, leaf: .visibility, targetScope: leafScope,
                    isGlobalProductSwitch: false,
                    currentVisibility: curEntry?.visibility, targetVisibility: visibility,
                    overwritesUserOverride: presetHasVisibilityOverride(
                        layout, scope: leafScope, regionId: regionId, entryId: presetEntry.id),
                    requiresBindingAdoption: requiresBindingAdoption))
                leafOps.append(.setVisibility(UIPlacementSetVisibility(
                    target: UIPlacementTarget(scope: leafScope, regionId: regionId, id: presetEntry.id),
                    visibility: visibility)))
            }
        }

        var operations: [UIPlacementOp] = []
        if !adoptionConfirmations.isEmpty {
            operations.append(.adoptRecommendation(UIPlacementAdoptRecommendation(
                revision: layout.revision, recommendationDigest: recommendation.digest,
                confirmed: adoptionConfirmations)))
        }
        operations.append(contentsOf: leafOps)
        return UIPlacementPresetPlan(
            available: true, presetId: presetId, scope: targetScope, revision: layout.revision,
            changes: changes, operations: operations,
            overrideCount: changes.filter(\.overwritesUserOverride).count,
            globalChangeCount: changes.filter(\.isGlobalProductSwitch).count)
    }

    private static func presetScopeLayers(_ scope: UIPlacementScope) -> [UIPlacementScope] {
        if scope.rawValue == "global" { return [scope] }
        return AppleUIPlacementScope(rawValue: scope.rawValue)?.layers ?? []
    }

    private static func presetHostsMatchScope(_ scope: UIPlacementScope, hosts: [String]) -> Bool {
        guard let separator = scope.rawValue.firstIndex(of: ":") else { return !hosts.isEmpty }
        return hosts.contains(String(scope.rawValue[..<separator]))
    }

    private static func presetEffective(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
                                        scope: UIPlacementScope, regionId: UIPlacementRegionID) -> PresetEffectiveState {
        let layers = presetScopeLayers(scope)
        let accepted = layers.flatMap { layer in
            layout.baseline.filter { $0.scope == layer && $0.regionId == regionId }
        } + layers.flatMap { layer in
            layout.overrides.filter { $0.scope == layer && $0.regionId == regionId }
        }
        let available = layers.flatMap { layer in
            recommendation.baseline.filter { $0.scope == layer && $0.regionId == regionId }
        }
        var activeHosts: [UIPlacementID: [String]] = [:]
        for bucket in available {
            for entry in bucket.entries ?? [] {
                if let binding = entry.binding { activeHosts[entry.id] = binding.hosts }
            }
        }
        let entries = combine(accepted).compactMap { entry -> UIPlacementEntry? in
            guard let binding = entry.binding, let visibility = entry.visibility,
                  UIPlacementVisibility.all.contains(visibility),
                  let hosts = activeHosts[entry.id] else { return nil }
            return UIPlacementEntry(
                id: entry.id,
                binding: UIPlacementBinding(group: binding.group, hosts: binding.hosts.filter(hosts.contains)),
                visibility: visibility, slot: entry.slot, variant: entry.variant)
        }
        return PresetEffectiveState(entries: entries, limit: accepted.reversed().compactMap(\.limit).first)
    }

    private static func presetRecommendation(_ recommendation: UIPlacementRecommendation,
                                             scope: UIPlacementScope,
                                             regionId: UIPlacementRegionID) -> PresetRecommendationState {
        let layers = presetScopeLayers(scope)
        let buckets = layers.flatMap { layer in
            recommendation.baseline.filter { $0.scope == layer && $0.regionId == regionId }
        }
        var entries: [UIPlacementID: UIPlacementEntry] = [:]
        for entry in combine(buckets) { entries[entry.id] = entry }
        var choices: [UIPlacementID: UIPlacementEntryChoices] = [:]
        for layer in layers {
            for choice in recommendation.entryChoices ?? [] where choice.scope == layer && choice.regionId == regionId {
                let previous = choices[choice.id]
                choices[choice.id] = UIPlacementEntryChoices(
                    scope: choice.scope, regionId: regionId, id: choice.id,
                    slots: choice.slots ?? previous?.slots,
                    variants: choice.variants ?? previous?.variants,
                    visibilities: choice.visibilities ?? previous?.visibilities)
            }
        }
        return PresetRecommendationState(defined: !buckets.isEmpty, entries: entries, choices: choices)
    }

    private static func presetHasLimitOverride(_ layout: UIPlacementLayout, scope: UIPlacementScope,
                                               regionId: UIPlacementRegionID) -> Bool {
        let layers = presetScopeLayers(scope)
        return layout.overrides.contains { bucket in
            bucket.regionId == regionId && layers.contains(bucket.scope) && bucket.limit != nil
        }
    }

    private static func presetHasVisibilityOverride(_ layout: UIPlacementLayout, scope: UIPlacementScope,
                                                    regionId: UIPlacementRegionID, entryId: UIPlacementID) -> Bool {
        let layers = presetScopeLayers(scope)
        return layout.overrides.contains { bucket in
            bucket.regionId == regionId && layers.contains(bucket.scope)
                && (bucket.entries ?? []).contains { entry in
                    entry.id == entryId && entry.visibility.map { UIPlacementVisibility.all.contains($0) } == true
                }
        }
    }

    /// Scopes narrower than `global` in `scope`'s inheritance chain that hold an explicit visibility override for
    /// this entry; their `clear_override` leaves are returned in layer order.
    private static func presetVisibilityOverrideScopes(_ layout: UIPlacementLayout, scope: UIPlacementScope,
                                                       regionId: UIPlacementRegionID,
                                                       entryId: UIPlacementID) -> [UIPlacementScope] {
        let global = UIPlacementScope("global")
        return presetScopeLayers(scope).filter { $0 != global }.filter { layer in
            layout.overrides.contains { bucket in
                bucket.scope == layer && bucket.regionId == regionId
                    && (bucket.entries ?? []).contains { entry in
                        entry.id == entryId && entry.visibility.map { UIPlacementVisibility.all.contains($0) } == true
                    }
            }
        }
    }
}

// MARK: - Whole-layout recommendation update planning

public extension UIPlacementProjection {
    /// Plan the real leaf diff between the current effective layout and the server recommendation across every
    /// Apple-managed region in `regions`, in one client scope.
    ///
    /// Mirrors Web `planRegionGroupedAdopt` and the server `adopt_recommendation` rules:
    /// - Resolves the current effective layout along `global`, the form factor and the client scope, and combines
    ///   the recommendation layers in the same order.
    /// - Marks changes that replace an explicit override at the client scope `overwritesUserOverride`, so the
    ///   default selection protects the person's customizations.
    /// - Skips leaves masked by an ancestor-scope override, entries the client does not register or bind to its host,
    ///   and entries the recommendation does not offer to this scope.
    /// - Entry presentation leaves (`slot`, `entry_variant`) are planned only when the negotiated entry-presentation
    ///   view is active, matching Web's `unified` flag. Protected entries keep their locked visibility.
    static func planRecommendationUpdate(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
                                         scope: AppleUIPlacementScope, regions: [UIPlacementRegion],
                                         entryPresentation: Bool = true) -> UIPlacementRecommendationPlan {
        let clientScope = UIPlacementScope(scope.rawValue)
        let unavailable = UIPlacementRecommendationPlan(
            available: false, scope: clientScope, revision: layout.revision,
            recommendationDigest: recommendation.digest)
        guard !layout.revision.rawValue.isEmpty, !recommendation.digest.isEmpty, !scope.layers.isEmpty else {
            return unavailable
        }
        let layers = scope.layers
        var groups: [UIPlacementRecommendationRegion] = []
        for region in regions {
            let changes = planRegionRecommendationUpdate(
                layout: layout, recommendation: recommendation, scope: scope, layers: layers,
                clientScope: clientScope, region: region, entryPresentation: entryPresentation)
            if !changes.isEmpty {
                groups.append(UIPlacementRecommendationRegion(regionId: region.id, changes: changes))
            }
        }
        return UIPlacementRecommendationPlan(
            available: true, scope: clientScope, revision: layout.revision,
            recommendationDigest: recommendation.digest, regions: groups)
    }

    private struct RecommendationEffective {
        let entries: [UIPlacementEntry]
        let limit: Int?
        let variant: UIPlacementVariantID?
        let indent: UIPlacementIndent?
    }

    private static func planRegionRecommendationUpdate(
        layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
        scope: AppleUIPlacementScope, layers: [UIPlacementScope], clientScope: UIPlacementScope,
        region: UIPlacementRegion, entryPresentation: Bool
    ) -> [UIPlacementRecommendationChange] {
        let regionId = region.id
        let recLayers = layers.flatMap { layer in
            recommendation.baseline.filter { $0.regionId == regionId && $0.scope == layer }
        }
        guard !recLayers.isEmpty else { return [] }
        let combinedRec = combine(recLayers)
        var recEntries: [UIPlacementID: UIPlacementEntry] = [:]
        for entry in combinedRec { recEntries[entry.id] = entry }
        let recOrder = combinedRec.map(\.id)
        var recLimit: Int?
        var recVariant: UIPlacementVariantID?
        var recIndent: UIPlacementIndent?
        for bucket in recLayers {
            if let limit = bucket.limit { recLimit = limit }
            if let variant = bucket.variant { recVariant = variant }
            if let indent = bucket.indent {
                recIndent = UIPlacementIndent(
                    headingUnits: indent.headingUnits ?? recIndent?.headingUnits,
                    rowUnits: indent.rowUnits ?? recIndent?.rowUnits,
                    anchor: indent.anchor ?? recIndent?.anchor)
            }
        }

        let baseLayers = layers.flatMap { layer in
            layout.baseline.filter { $0.regionId == regionId && $0.scope == layer }
        }
        let overrideLayers = layers.flatMap { layer in
            layout.overrides.filter { $0.regionId == regionId && $0.scope == layer }
        }
        let effective = recommendationEffective(
            recommendation: recommendation, layers: layers, regionId: regionId,
            baseLayers: baseLayers, overrideLayers: overrideLayers)
        var currentEntries: [UIPlacementID: UIPlacementEntry] = [:]
        var currentOrder: [UIPlacementID] = []
        for entry in effective.entries where region.contains(entry.id) && scope.implements(entry) {
            currentEntries[entry.id] = entry
            currentOrder.append(entry.id)
        }

        let exactOverrides = layout.overrides.filter { $0.regionId == regionId && $0.scope == clientScope }
        let ancestorOverrides = layout.overrides.filter {
            $0.regionId == regionId && $0.scope != clientScope && layers.contains($0.scope)
        }
        let choicesByEntry = recommendationEntryChoices(recommendation, regionId: regionId, layers: layers)

        func hasEntryOverride(_ buckets: [UIPlacementBucket], _ id: UIPlacementID, _ leaf: UIPlacementLeaf) -> Bool {
            buckets.contains { bucket in
                (bucket.entries ?? []).contains { entry in
                    guard entry.id == id else { return false }
                    switch leaf {
                    case .visibility:
                        return entry.visibility.map { UIPlacementVisibility.all.contains($0) } == true
                    case .slot:
                        return entry.slot != nil
                    case .entryVariant:
                        return entry.variant != nil
                    default:
                        return false
                    }
                }
            }
        }
        func hasOrderOverride(_ buckets: [UIPlacementBucket], _ id: UIPlacementID) -> Bool {
            buckets.contains { ($0.order ?? []).contains(id) }
        }
        func hasIndentOverride(_ buckets: [UIPlacementBucket]) -> Bool {
            buckets.contains { indentOverridePresent($0.indent) }
        }

        var changes: [UIPlacementRecommendationChange] = []
        func push(_ change: UIPlacementRecommendationChange) { changes.append(change) }

        var recApplicableOrder: [UIPlacementID] = []
        for id in recOrder {
            guard region.contains(id), let recEntry = recEntries[id], let binding = recEntry.binding,
                  scope.implements(UIPlacementEntry(id: id, binding: binding)) else { continue }
            let choices = choicesByEntry[id]
            var recVisAllowed: UIPlacementVisibility?
            if let visibility = recEntry.visibility, UIPlacementVisibility.all.contains(visibility),
               choices?.visibilities == nil || choices?.visibilities?.contains(visibility) == true {
                recVisAllowed = visibility
            }
            let entryTarget = UIPlacementTarget(scope: clientScope, regionId: regionId, id: id)

            if let curEntry = currentEntries[id] {
                recApplicableOrder.append(id)
                let visLocked = region.protectedEntries.contains(id)
                if let curVis = curEntry.visibility, !visLocked, let recVis = recVisAllowed,
                   recVis != curVis, !hasEntryOverride(ancestorOverrides, id, .visibility) {
                    push(UIPlacementRecommendationChange(
                        regionId: regionId, entryId: id, leaf: .visibility, targetScope: clientScope,
                        confirmations: [UIPlacementConfirmation(target: entryTarget, leaf: .visibility)],
                        currentValue: .visibility(curVis),
                        recommendedValue: .visibility(recVis),
                        overwritesUserOverride: hasEntryOverride(exactOverrides, id, .visibility)))
                }
                if entryPresentation, let slot = recEntry.slot, !slot.rawValue.isEmpty,
                   choices?.slots?.contains(slot) == true, slot != curEntry.slot,
                   !hasEntryOverride(ancestorOverrides, id, .slot) {
                    push(UIPlacementRecommendationChange(
                        regionId: regionId, entryId: id, leaf: .slot, targetScope: clientScope,
                        confirmations: [UIPlacementConfirmation(target: entryTarget, leaf: .slot)],
                        currentValue: curEntry.slot.map { .slot($0) }, recommendedValue: .slot(slot),
                        overwritesUserOverride: hasEntryOverride(exactOverrides, id, .slot)))
                }
                if entryPresentation, let variant = recEntry.variant, !variant.rawValue.isEmpty,
                   choices?.variants?.contains(variant) == true, variant != curEntry.variant,
                   !hasEntryOverride(ancestorOverrides, id, .entryVariant) {
                    push(UIPlacementRecommendationChange(
                        regionId: regionId, entryId: id, leaf: .entryVariant, targetScope: clientScope,
                        confirmations: [UIPlacementConfirmation(target: entryTarget, leaf: .entryVariant)],
                        currentValue: curEntry.variant.map { .entryVariant($0) },
                        recommendedValue: .entryVariant(variant),
                        overwritesUserOverride: hasEntryOverride(exactOverrides, id, .entryVariant)))
                }
                continue
            }

            // Unadopted entry: confirming `binding` adopts host applicability and seeds visibility when the baseline
            // has none.
            let baseVis = baseLayers.flatMap { $0.entries ?? [] }
                .last { $0.id == id && $0.visibility != nil }?.visibility
            guard let seededVis = baseVis ?? recVisAllowed else { continue }
            var confirmations = [UIPlacementConfirmation(target: entryTarget, leaf: .binding)]
            if entryPresentation, let slot = recEntry.slot, !slot.rawValue.isEmpty,
               choices?.slots?.contains(slot) == true {
                confirmations.append(UIPlacementConfirmation(target: entryTarget, leaf: .slot))
            }
            if entryPresentation, let variant = recEntry.variant, !variant.rawValue.isEmpty,
               choices?.variants?.contains(variant) == true {
                confirmations.append(UIPlacementConfirmation(target: entryTarget, leaf: .entryVariant))
            }
            push(UIPlacementRecommendationChange(
                regionId: regionId, entryId: id, leaf: .binding, targetScope: clientScope,
                confirmations: confirmations, currentValue: nil,
                recommendedValue: .visibility(seededVis), overwritesUserOverride: false))
        }

        let recApplicableSet = Set(recApplicableOrder)
        let currentCommon = currentOrder.filter { recApplicableSet.contains($0) }
        if currentCommon.count > 1 {
            var seen = Set<UIPlacementID>()
            var baseEntryIds: [UIPlacementID] = []
            for bucket in baseLayers {
                for entry in bucket.entries ?? [] where seen.insert(entry.id).inserted {
                    baseEntryIds.append(entry.id)
                }
            }
            let initialBaselineOrder = acceptedPlacementOrder(baseEntryIds, layers: baseLayers)
            let initialExactOrder = exactOverrides.last?.order ?? []
            let orderIds = planRecommendedOrderConfirmations(
                currentCommon: currentCommon, recApplicableOrder: recApplicableOrder, recOrder: recOrder,
                initialBaselineOrder: initialBaselineOrder, ancestorOverrides: ancestorOverrides,
                initialExactOrder: initialExactOrder,
                isAncestorLocked: { hasOrderOverride(ancestorOverrides, $0) })
            for id in orderIds {
                guard let curPos = currentCommon.firstIndex(of: id),
                      let recIdx = recApplicableOrder.firstIndex(of: id) else { continue }
                let target = UIPlacementTarget(scope: clientScope, regionId: regionId, id: id)
                push(UIPlacementRecommendationChange(
                    regionId: regionId, entryId: id, leaf: .order, targetScope: clientScope,
                    confirmations: [UIPlacementConfirmation(target: target, leaf: .order)],
                    currentValue: .order(curPos + 1), recommendedValue: .order(recIdx + 1),
                    overwritesUserOverride: hasOrderOverride(exactOverrides, id)))
            }
        }

        let regionTarget = UIPlacementTarget(scope: clientScope, regionId: regionId)
        if let recLimit, effective.limit != recLimit,
           !ancestorOverrides.contains(where: { $0.limit != nil }) {
            push(UIPlacementRecommendationChange(
                regionId: regionId, leaf: .limit, targetScope: clientScope,
                confirmations: [UIPlacementConfirmation(target: regionTarget, leaf: .limit)],
                currentValue: effective.limit.map { .limit($0) }, recommendedValue: .limit(recLimit),
                overwritesUserOverride: exactOverrides.contains { $0.limit != nil }))
        }
        if let recVariant, effective.variant != recVariant,
           !ancestorOverrides.contains(where: { $0.variant != nil }) {
            push(UIPlacementRecommendationChange(
                regionId: regionId, leaf: .variant, targetScope: clientScope,
                confirmations: [UIPlacementConfirmation(target: regionTarget, leaf: .variant)],
                currentValue: effective.variant.map { .variant($0) }, recommendedValue: .variant(recVariant),
                overwritesUserOverride: exactOverrides.contains { $0.variant != nil }))
        }
        if let choice = recommendation.indentChoices?.first(where: {
            $0.scope == clientScope && $0.regionId == regionId
        }) {
            let recHeading = recIndent?.headingUnits ?? choice.defaultHeadingUnits
            let recRow = recIndent?.rowUnits ?? choice.defaultRowUnits
            let recAnchor = recIndent?.anchor ?? choice.defaultAnchor
            let curHeading = effective.indent?.headingUnits ?? choice.defaultHeadingUnits
            let curRow = effective.indent?.rowUnits ?? choice.defaultRowUnits
            let curAnchor = effective.indent?.anchor ?? choice.defaultAnchor
            let recAllowed = recHeading >= choice.minHeadingUnits && recHeading <= choice.maxHeadingUnits
                && recRow >= choice.minRowUnits && recRow <= choice.maxRowUnits
                && choice.anchors.contains(recAnchor)
            if recAllowed,
               curHeading != recHeading || curRow != recRow || curAnchor != recAnchor,
               !hasIndentOverride(ancestorOverrides) {
                push(UIPlacementRecommendationChange(
                    regionId: regionId, leaf: .indent, targetScope: clientScope,
                    confirmations: [UIPlacementConfirmation(target: regionTarget, leaf: .indent)],
                    currentValue: .indent(UIPlacementIndent(headingUnits: curHeading, rowUnits: curRow, anchor: curAnchor)),
                    recommendedValue: .indent(UIPlacementIndent(headingUnits: recHeading, rowUnits: recRow, anchor: recAnchor)),
                    overwritesUserOverride: exactOverrides.contains { indentOverridePresent($0.indent) }))
            }
        }
        return changes
    }

    private static func indentOverridePresent(_ indent: UIPlacementIndent?) -> Bool {
        guard let indent else { return false }
        return indent.headingUnits != nil || indent.rowUnits != nil || indent.anchor != nil
    }

    private static func recommendationEffective(
        recommendation: UIPlacementRecommendation, layers: [UIPlacementScope],
        regionId: UIPlacementRegionID, baseLayers: [UIPlacementBucket],
        overrideLayers: [UIPlacementBucket]
    ) -> RecommendationEffective {
        let accepted = baseLayers + overrideLayers
        var activeHosts: [UIPlacementID: [String]] = [:]
        for layer in layers {
            for bucket in recommendation.baseline where bucket.regionId == regionId && bucket.scope == layer {
                for entry in bucket.entries ?? [] {
                    if let binding = entry.binding { activeHosts[entry.id] = binding.hosts }
                }
            }
        }
        var entries: [UIPlacementEntry] = []
        for entry in combine(accepted) {
            guard let binding = entry.binding, let visibility = entry.visibility,
                  UIPlacementVisibility.all.contains(visibility),
                  let hosts = activeHosts[entry.id] else { continue }
            entries.append(UIPlacementEntry(
                id: entry.id,
                binding: UIPlacementBinding(group: binding.group, hosts: binding.hosts.filter(hosts.contains)),
                visibility: visibility, slot: entry.slot, variant: entry.variant))
        }
        var indent: UIPlacementIndent?
        for bucket in accepted {
            if let value = bucket.indent {
                indent = UIPlacementIndent(
                    headingUnits: value.headingUnits ?? indent?.headingUnits,
                    rowUnits: value.rowUnits ?? indent?.rowUnits,
                    anchor: value.anchor ?? indent?.anchor)
            }
        }
        return RecommendationEffective(
            entries: entries,
            limit: accepted.reversed().compactMap(\.limit).first,
            variant: accepted.reversed().compactMap(\.variant).first,
            indent: indent)
    }

    private static func recommendationEntryChoices(
        _ recommendation: UIPlacementRecommendation, regionId: UIPlacementRegionID,
        layers: [UIPlacementScope]
    ) -> [UIPlacementID: UIPlacementEntryChoices] {
        var result: [UIPlacementID: UIPlacementEntryChoices] = [:]
        for layer in layers {
            for choice in recommendation.entryChoices ?? [] where choice.scope == layer && choice.regionId == regionId {
                let previous = result[choice.id]
                result[choice.id] = UIPlacementEntryChoices(
                    scope: choice.scope, regionId: regionId, id: choice.id,
                    slots: choice.slots ?? previous?.slots,
                    variants: choice.variants ?? previous?.variants,
                    visibilities: choice.visibilities ?? previous?.visibilities)
            }
        }
        return result
    }

    /// Mirror Web `acceptedPlacementOrder`: resolve membership first, then permute only occupied positions.
    private static func acceptedPlacementOrder(_ ids: [UIPlacementID],
                                               layers: [UIPlacementBucket]) -> [UIPlacementID] {
        var positions: [UIPlacementID] = []
        var seen = Set<UIPlacementID>()
        for id in ids where seen.insert(id).inserted { positions.append(id) }
        for layer in layers {
            for id in layer.order ?? [] where seen.insert(id).inserted { positions.append(id) }
        }
        for layer in layers {
            guard let order = layer.order, !order.isEmpty else { continue }
            positions = permuteOrder(positions, order: order)
        }
        return positions
    }

    /// Mirror server `combine` / Web `permuteOrder`: apply a layer's order to the positions its IDs occupy.
    private static func permuteOrder(_ ids: [UIPlacementID], order: [UIPlacementID]) -> [UIPlacementID] {
        let idSet = Set(ids)
        let ordered = order.filter { idSet.contains($0) }
        guard !ordered.isEmpty else { return ids }
        let ranked = Set(ordered)
        var next = 0
        return ids.map { id in
            guard ranked.contains(id), next < ordered.count else { return id }
            defer { next += 1 }
            return ordered[next]
        }
    }

    /// Mirror server `recommendedOrder(before, recommended, id)` in `edit.go`.
    private static func applyRecommendedOrder(_ beforeIds: [UIPlacementID], _ recIds: [UIPlacementID],
                                              _ id: UIPlacementID) -> [UIPlacementID] {
        var ids = beforeIds
        guard let from = ids.firstIndex(of: id), let at = recIds.firstIndex(of: id) else { return ids }
        func moveOne(_ anchor: UIPlacementID, after: Bool) -> [UIPlacementID] {
            ids.remove(at: from)
            guard let anchorIndex = ids.firstIndex(of: anchor) else { return beforeIds }
            ids.insert(id, at: after ? anchorIndex + 1 : anchorIndex)
            return ids
        }
        if at + 1 < recIds.count {
            for anchor in recIds[(at + 1)...] where ids.contains(anchor) {
                return moveOne(anchor, after: false)
            }
        }
        if at > 0 {
            for index in stride(from: at - 1, through: 0, by: -1) {
                let anchor = recIds[index]
                if ids.contains(anchor) { return moveOne(anchor, after: true) }
            }
        }
        return ids
    }

    private static func countOrderInversions(_ actual: [UIPlacementID], _ target: [UIPlacementID]) -> Int {
        let rank = Dictionary(uniqueKeysWithValues: target.enumerated().map { ($0.element, $0.offset) })
        var inversions = 0
        for i in actual.indices {
            guard let ri = rank[actual[i]] else { continue }
            for j in (i + 1)..<actual.count {
                if let rj = rank[actual[j]], ri > rj { inversions += 1 }
            }
        }
        return inversions
    }

    private static func longestCommonSubsequence(_ current: [UIPlacementID],
                                                 _ desired: [UIPlacementID]) -> Set<UIPlacementID> {
        let m = current.count
        let n = desired.count
        var dp = Array(repeating: Array(repeating: 0, count: n + 1), count: m + 1)
        if m > 0 && n > 0 {
            for i in stride(from: m - 1, through: 0, by: -1) {
                for j in stride(from: n - 1, through: 0, by: -1) {
                    dp[i][j] = current[i] == desired[j]
                        ? dp[i + 1][j + 1] + 1
                        : max(dp[i + 1][j], dp[i][j + 1])
                }
            }
        }
        var kept = Set<UIPlacementID>()
        var i = 0
        var j = 0
        while i < m && j < n {
            if current[i] == desired[j] {
                kept.insert(current[i])
                i += 1
                j += 1
            } else if dp[i + 1][j] >= dp[i][j + 1] {
                i += 1
            } else {
                j += 1
            }
        }
        return kept
    }

    private struct OrderCandidate {
        let confirmed: [UIPlacementID]
        let inversions: Int
        let sameIndexCount: Int
    }

    /// Mirror Web `planRecommendedOrderConfirmations` (#36099): find the smallest sequence of `order` confirmations
    /// whose server execution transforms the current common order into the recommended applicable order.
    private static func planRecommendedOrderConfirmations(
        currentCommon: [UIPlacementID], recApplicableOrder: [UIPlacementID], recOrder: [UIPlacementID],
        initialBaselineOrder: [UIPlacementID], ancestorOverrides: [UIPlacementBucket],
        initialExactOrder: [UIPlacementID], isAncestorLocked: (UIPlacementID) -> Bool
    ) -> [UIPlacementID] {
        guard currentCommon.count > 1 else { return [] }
        if currentCommon == recApplicableOrder { return [] }
        let recApplicableSet = Set(recApplicableOrder)
        let useBaseline = currentCommon.allSatisfy { initialBaselineOrder.contains($0) }
        let startBase = useBaseline ? initialBaselineOrder : currentCommon
        let startExact = useBaseline ? initialExactOrder : []

        func effectiveCommon(_ baseOrder: [UIPlacementID], _ exactOrder: [UIPlacementID]) -> [UIPlacementID] {
            var effective = baseOrder
            for bucket in ancestorOverrides {
                if let order = bucket.order, !order.isEmpty {
                    effective = permuteOrder(effective, order: order)
                }
            }
            if !exactOrder.isEmpty { effective = permuteOrder(effective, order: exactOrder) }
            return effective.filter { recApplicableSet.contains($0) }
        }

        func runSequence(_ confirmed: [UIPlacementID]) -> OrderCandidate {
            var baseOrder = startBase
            var exactOrder = startExact
            for id in confirmed {
                baseOrder = applyRecommendedOrder(baseOrder, recOrder, id)
                exactOrder.removeAll { $0 == id }
            }
            let result = effectiveCommon(baseOrder, exactOrder)
            let sameIndex = confirmed.filter {
                currentCommon.firstIndex(of: $0) == recApplicableOrder.firstIndex(of: $0)
            }.count
            return OrderCandidate(confirmed: confirmed,
                                  inversions: countOrderInversions(result, recApplicableOrder),
                                  sameIndexCount: sameIndex)
        }

        // Candidate 1: non-LCS movable entries in reverse recommended order.
        let keptInPlace = longestCommonSubsequence(currentCommon, recApplicableOrder)
        var lcsConfirmed: [UIPlacementID] = []
        for index in stride(from: recApplicableOrder.count - 1, through: 0, by: -1) {
            let id = recApplicableOrder[index]
            if keptInPlace.contains(id) || isAncestorLocked(id) { continue }
            lcsConfirmed.append(id)
        }
        let candidate1 = runSequence(lcsConfirmed)

        // Candidates 2 & 3: reverse suffix passes, relative and adjacent.
        enum SuffixMode { case relative, adjacent }
        func runSuffixPass(_ mode: SuffixMode) -> OrderCandidate {
            var confirmed: [UIPlacementID] = []
            var seen = Set<UIPlacementID>()
            var simBase = startBase
            var simExact = startExact
            func confirmOne(_ id: UIPlacementID) {
                if seen.contains(id) || isAncestorLocked(id) { return }
                seen.insert(id)
                confirmed.append(id)
                simBase = applyRecommendedOrder(simBase, recOrder, id)
                simExact.removeAll { $0 == id }
            }
            func sweep() {
                guard recApplicableOrder.count > 1 else { return }
                for index in stride(from: recApplicableOrder.count - 2, through: 0, by: -1) {
                    let id = recApplicableOrder[index]
                    let nextId = recApplicableOrder[index + 1]
                    if isAncestorLocked(id) { continue }
                    let effective = effectiveCommon(simBase, simExact)
                    let curPos = effective.firstIndex(of: id) ?? -1
                    let nextPos = effective.firstIndex(of: nextId) ?? -1
                    let needsMove = mode == .relative ? curPos > nextPos : curPos != nextPos - 1
                    if needsMove { confirmOne(id) }
                }
            }
            sweep()
            if countOrderInversions(effectiveCommon(simBase, simExact), recApplicableOrder) > 0 {
                for index in stride(from: recApplicableOrder.count - 1, through: 0, by: -1) {
                    let id = recApplicableOrder[index]
                    if !isAncestorLocked(id) && simExact.contains(id) { confirmOne(id) }
                }
                sweep()
            }
            return runSequence(confirmed)
        }

        let candidates = [candidate1, runSuffixPass(.relative), runSuffixPass(.adjacent)]
        let ranked = candidates.enumerated().sorted { left, right in
            let a = left.element
            let b = right.element
            if a.inversions != b.inversions { return a.inversions < b.inversions }
            if a.confirmed.count != b.confirmed.count { return a.confirmed.count < b.confirmed.count }
            if a.sameIndexCount != b.sameIndexCount { return a.sameIndexCount < b.sameIndexCount }
            return left.offset < right.offset
        }
        return ranked[0].element.confirmed
    }
}
