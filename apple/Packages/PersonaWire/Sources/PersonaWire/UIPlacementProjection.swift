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
