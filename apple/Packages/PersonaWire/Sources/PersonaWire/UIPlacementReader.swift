import Foundation
import Observation

/// The optional placement capability and full-access public owner advertised by the Hub.
public struct UIPlacementHello: Decodable, Sendable {
    public static let feature = "ui_placements_v1"
    public static let entryPresentationFeature = "ui_placements_entry_presentation_v1"
    public static let invalidationType = "ui_placements_changed"
    public static let path = "/api/v1/navigation/placements"

    public static func privatePath(_ manager: UIPlacementManagerID) throws -> String {
        let id = manager.rawValue
        let unreserved = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")
        guard !id.isEmpty, id != ".", id != "..", let segment = id.addingPercentEncoding(withAllowedCharacters: unreserved) else {
            throw CocoaError(.coderInvalidValue)
        }
        return "/api/v1/managers/\(segment)/navigation/placements"
    }

    public let owner: UIPlacementOwnerRef?
    public let advertisesPlacements: Bool
    public let publicView: String?
    public var canRead: Bool { owner != nil && advertisesPlacements }

    public init(features: [String], owner: UIPlacementOwnerRef?) {
        self.owner = owner.flatMap { owner in
            owner.kind == .hubPublic && !owner.hubScope.isEmpty && !owner.managerId.rawValue.isEmpty ? owner : nil
        }
        advertisesPlacements = features.contains(Self.feature)
        publicView = advertisesPlacements && features.contains(Self.entryPresentationFeature) ? Self.entryPresentationFeature : nil
    }

    private enum CodingKeys: String, CodingKey {
        case features
        case owner = "ui_placements_owner"
    }

    public init(from decoder: Decoder) throws {
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        self.init(features: (try? fields.decode([String].self, forKey: .features)) ?? [],
                  owner: try? fields.decode(UIPlacementOwnerRef.self, forKey: .owner))
    }
}

/// Per-pairing placement state for the regions owned by one layout. The last good projection stays usable for the same
/// owner while it is offline. Editing requires both a current snapshot and a writer for that pairing.
@MainActor @Observable
public final class UIPlacementReader {
    public typealias Read = @MainActor () async throws -> Data
    public typealias Write = @MainActor (UIPlacementPatch) async throws -> Data

    public enum Status: String, Sendable {
        case loading, ready, saving, legacyHub, unavailable, readOnly
    }

    public enum Feedback: String, Sendable {
        case conflict, saveFailed
    }

    public enum Edit: Sendable {
        case setVisibility(UIPlacementVisibility)
        case restoreDefault
        case setEntryVariant(UIPlacementEntryVariantID)
        case restoreEntryVariant
    }

    public struct Editor: Equatable, Sendable {
        public let status: Status
        public let visibility: UIPlacementVisibility?
        public let hasOverride: Bool
        public let visibilities: [UIPlacementVisibility]
        public let variants: [UIPlacementEntryVariantID]
        public let hasVariantOverride: Bool
        public let canRetry: Bool
        public let feedback: Feedback?
    }

    /// The outcome of `applyPreset(_:)`.
    public enum PresetApplyOutcome: Equatable, Sendable {
        /// The single tagged batch committed and the receipt was installed.
        case applied
        /// Every preset leaf already matched; no PATCH was sent.
        case noChange
        /// No ready snapshot, the Hub omitted the preset catalog or ID, or the state is not editable.
        case unavailable
        /// The layout cannot be written on this pairing.
        case readOnly
        /// A 409 or revision/recommendation conflict refreshed the snapshot; nothing was replayed.
        case conflict
        /// The write failed without a conflict.
        case failed
    }

    /// The outcome of `applyRecommendationUpdate(selecting:)`.
    public enum RecommendationUpdateOutcome: Equatable, Sendable {
        /// The single atomic adoption batch committed and the receipt was installed.
        case applied
        /// The current layout already matches the recommendation; no PATCH was sent.
        case noChange
        /// No ready snapshot, the plan is unavailable, or the selection cannot form a valid batch.
        case unavailable
        /// The layout cannot be written on this pairing.
        case readOnly
        /// A 409 or revision/recommendation conflict refreshed the snapshot; nothing was replayed.
        case conflict
        /// The write failed without a conflict.
        case failed
    }

    /// The outcome of `undoProtectedChange()`.
    public enum ProtectedUndoOutcome: Equatable, Sendable {
        /// The single-slot protected undo restored the pre-image and was consumed.
        case restored
        /// No protected undo is bound to the current revision or the state is not editable.
        case unavailable
        /// The layout cannot be written on this pairing.
        case readOnly
        /// A conflict rejected the undo and refreshed the snapshot; nothing was replayed.
        case conflict
        /// The write failed without a conflict.
        case failed
    }

    private enum CommitOutcome: Sendable {
        case saved, conflict, readOnly, unavailable, failed
    }

    public struct HTTPFailure: Error, Sendable {
        let status: Int
        let code: UIPlacementRejectCode

        public init(status: Int, code: String? = nil) {
            self.status = status
            self.code = UIPlacementRejectCode(rawValue: code ?? "")
        }

        var requiresReread: Bool {
            status == 409 || [.revisionConflict, .recommendationConflict, .anchorUnavailable].contains(code)
        }
    }

    public var projection: UIPlacementProjection? { projection(in: defaultRegion) }
    /// The built-in layout presets advertised by the current recommendation; empty on older Hubs.
    public private(set) var presets: [UIPlacementPreset] = []
    /// The server-protected single-step undo bound to the current layout revision; nil when absent or stale.
    public private(set) var protectedUndo: UIPlacementProtectedUndo?
    /// The whole-layout recommendation diff for every registered region in this client's scope. Derived from the
    /// current snapshot by the pure planner; unavailable before a snapshot or on older Hubs without a digest.
    public private(set) var recommendationUpdatePlan: UIPlacementRecommendationPlan
    private var projections: [UIPlacementRegionID: UIPlacementProjection] = [:]
    @ObservationIgnored public var onProjectionChanged: (() -> Void)?
    @ObservationIgnored public var onEditorChanged: (() -> Void)?
    private var hasCurrentProjection = false
    private var status: Status = .loading {
        didSet {
            switch status {
            case .legacyHub, .unavailable, .readOnly:
                if hasCurrentProjection { hasCurrentProjection = false }
            case .ready:
                if !hasCurrentProjection { hasCurrentProjection = true }
            case .loading, .saving:
                break
            }
            if oldValue != status { onEditorChanged?() }
        }
    }
    private var feedback: Feedback? {
        didSet { if oldValue != feedback { onEditorChanged?() } }
    }
    private var entries: [UIPlacementRegionID: [UIPlacementID: UIPlacementProjection.EditEntry]] = [:]
    @ObservationIgnored private var owner: UIPlacementOwnerRef?
    private var document: Document?
    @ObservationIgnored private var read: Read?
    @ObservationIgnored private var write: Write?
    @ObservationIgnored private var canRead = false
    @ObservationIgnored private var entryPresentation = false
    @ObservationIgnored private var refresh: Task<Void, Never>?
    @ObservationIgnored private var save: Task<CommitOutcome, Never>?
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var pendingRevision: UIPlacementRevision?
    @ObservationIgnored private var readAfterSave = false
    private let scope: AppleUIPlacementScope
    private let defaultRegion: UIPlacementRegionID
    private let regions: [UIPlacementRegion]

    public convenience init(scope: AppleUIPlacementScope, region: UIPlacementRegion) {
        self.init(scope: scope, region: region, additionalRegions: [])
    }

    public init(scope: AppleUIPlacementScope, region: UIPlacementRegion, additionalRegions: [UIPlacementRegion]) {
        self.scope = scope
        defaultRegion = region.id
        regions = [region] + additionalRegions
        recommendationUpdatePlan = UIPlacementRecommendationPlan(
            available: false, scope: UIPlacementScope(scope.rawValue), revision: UIPlacementRevision(""))
    }

    public func projection(in region: UIPlacementRegionID) -> UIPlacementProjection? {
        projections[region]
    }

    /// A surface that falls back to native placement when editing is unavailable can use the current projection.
    public func currentProjection(in region: UIPlacementRegionID) -> UIPlacementProjection? {
        hasCurrentProjection ? projection(in: region) : nil
    }

    @discardableResult
    public func hello(_ hello: UIPlacementHello, privateManager: UIPlacementManagerID? = nil,
                      write: Write? = nil, read: @escaping Read) -> Task<Void, Never>? {
        let target = hello.owner.map { publicOwner in
            privateManager.map {
                UIPlacementOwnerRef(kind: .assistantPrivate, hubScope: publicOwner.hubScope, managerId: $0)
            } ?? publicOwner
        }
        // A full-access hello identifies the Hub even if its public owner is offline. The private route
        // negotiates support with the addressed assistant independently.
        let supported = privateManager == nil ? hello.canRead : target != nil
        refresh?.cancel()
        // An answer or pending save for a different view cannot be reused after a downgrade.
        let presentation = privateManager == nil && hello.publicView != nil
        if owner != target || presentation != entryPresentation { reset() }
        entryPresentation = presentation
        owner = target
        self.read = owner == nil ? nil : read
        self.write = owner == nil ? nil : write
        canRead = supported
        if status == .saving, canRead {
            readAfterSave = true
            return nil
        }
        save?.cancel()
        generation += 1
        pendingRevision = nil
        readAfterSave = false
        feedback = nil
        if canRead { return reread() }
        status = owner != nil ? .unavailable : hello.advertisesPlacements ? .readOnly : .legacyHub
        return nil
    }

    @discardableResult
    public func invalidate(_ event: UIPlacementInvalidation) -> Task<Void, Never>? {
        // The opted-in event is also a capability signal when the fixed owner was offline at hello.
        guard event.owner == owner, !event.revision.rawValue.isEmpty else { return nil }
        if status == .saving {
            pendingRevision = event.revision
            return nil
        }
        guard event.revision != document?.layout.revision || status == .unavailable else { return nil }
        canRead = true
        return reread()
    }

    public func reset() {
        refresh?.cancel()
        save?.cancel()
        refresh = nil
        save = nil
        generation += 1
        owner = nil
        read = nil
        write = nil
        canRead = false
        entryPresentation = false
        pendingRevision = nil
        readAfterSave = false
        feedback = nil
        install(nil)
        if hasCurrentProjection { hasCurrentProjection = false }
        status = .loading
    }

    public func editor(for id: UIPlacementID? = nil, in region: UIPlacementRegionID? = nil) -> Editor {
        let region = region ?? defaultRegion
        let editable = entries[region]
        let entry = id.flatMap { editable?[$0] }
        let isOrdered = regions.contains { $0.id == region && !$0.defaultOrder.isEmpty }
        let unavailable = id != nil ? entry == nil : isOrdered && editable?.isEmpty != false
        return Editor(status: status == .ready && (write == nil || unavailable) ? .readOnly : status,
                      visibility: id.flatMap { projection(in: region)?.visibility(of: $0) },
                      hasOverride: id == nil ? editable?.values.contains { $0.hasOverride || $0.hasOrderOverride || $0.hasVariantOverride } == true
                          : entry?.hasOverride == true,
                      visibilities: entry?.visibilities ?? [], variants: entry?.variants ?? [], hasVariantOverride: entry?.hasVariantOverride == true,
                      canRetry: status == .unavailable && canRead,
                      feedback: feedback)
    }

    public func retry() {
        guard status == .unavailable, canRead else { return }
        feedback = nil
        reread()
    }

    /// A library change can change the recommendation without changing the layout revision.
    public func recommendationChanged() {
        guard canRead else { return }
        if status == .saving { readAfterSave = true } else { reread() }
    }

    public func edit(_ edit: Edit, entry id: UIPlacementID, in region: UIPlacementRegionID? = nil) async {
        guard status == .ready, let document,
              let region = regions.first(where: { $0.id == region ?? defaultRegion }),
              let entry = entries[region.id]?[id] else { return }
        let target = target(id, in: region.id)
        let operations: [UIPlacementOp]
        switch edit {
        case .setVisibility(let visibility):
            guard !region.protectedEntries.contains(id), entry.visibilities.contains(visibility) else { return }
            operations = adoption(in: region, editing: id, document: document)
                + [.setVisibility(UIPlacementSetVisibility(target: target, visibility: visibility))]
        case .restoreDefault:
            guard entry.hasOverride else { return }
            operations = [.clearOverride(UIPlacementClearOverride(target: target, leaf: .visibility))]
        case .setEntryVariant(let variant):
            guard entry.variants.contains(variant) else { return }
            operations = adoption(in: region, editing: id, document: document)
                + [.setEntryVariant(.init(target: target, variant: variant))]
        case .restoreEntryVariant:
            guard entry.hasVariantOverride else { return }
            operations = [.clearOverride(.init(target: target, leaf: .entryVariant))]
        }

        await apply(operations)
    }

    public func moveBefore(_ id: UIPlacementID, before anchor: UIPlacementID, in region: UIPlacementRegionID) async {
        guard status == .ready, let document, id != anchor,
              let registration = regions.first(where: { $0.id == region }), !registration.defaultOrder.isEmpty,
              entries[region]?[id] != nil, entries[region]?[anchor] != nil else { return }
        await apply(adoption(in: registration, editing: id, document: document)
            + [.moveBefore(UIPlacementMoveBefore(target: target(id, in: region), beforeId: anchor))])
    }

    /// Plan applying a server-advertised preset (default: `compact_focus`) in this client's scope from the current
    /// snapshot. Returns an unavailable plan before a snapshot is ready or when the recommendation omits the preset.
    public func planPresetApply(_ presetId: UIPlacementPresetID = .compactFocus) -> UIPlacementPresetPlan {
        guard let document else {
            return UIPlacementPresetPlan(available: false, presetId: presetId,
                                         scope: UIPlacementScope(scope.rawValue),
                                         revision: UIPlacementRevision(""))
        }
        return UIPlacementProjection.planPresetApply(layout: document.layout,
                                                      recommendation: document.recommendation,
                                                      scope: scope, presetId: presetId)
    }

    /// Apply a preset as one atomic PATCH tagged with its `preset_id`. A matching layout is a no-op without a PATCH;
    /// a 409 or revision conflict is rejected fail-closed, refreshes the snapshot and is never replayed.
    @discardableResult
    public func applyPreset(_ presetId: UIPlacementPresetID = .compactFocus) async -> PresetApplyOutcome {
        if status == .readOnly { return .readOnly }
        guard let document else { return .unavailable }
        guard status == .ready else { return .unavailable }
        guard write != nil else { return .readOnly }
        let plan = UIPlacementProjection.planPresetApply(layout: document.layout,
                                                          recommendation: document.recommendation,
                                                          scope: scope, presetId: presetId)
        guard plan.available else { return .unavailable }
        guard !plan.operations.isEmpty else { return .noChange }
        switch await apply(plan.operations, presetId: plan.presetId) {
        case .saved: return .applied
        case .conflict: return .conflict
        case .readOnly: return .readOnly
        case .unavailable: return .unavailable
        case .failed: return .failed
        }
    }

    /// Plan the whole-layout recommendation update for this client's registered regions from the current snapshot.
    public func planRecommendationUpdate() -> UIPlacementRecommendationPlan { recommendationUpdatePlan }

    /// Apply the selected recommendation changes as one atomic PATCH (one `adopt_recommendation` followed by the
    /// `clear_override` operations for explicitly selected overrides, never with `preset_id`). A matching layout or
    /// an empty selection is a no-op only when the plan has no changes; a 409 or revision/recommendation conflict is
    /// rejected fail-closed, refreshes the snapshot once and is never replayed.
    @discardableResult
    public func applyRecommendationUpdate(selecting keys: Set<String>) async -> RecommendationUpdateOutcome {
        if status == .readOnly { return .readOnly }
        guard document != nil else { return .unavailable }
        guard status == .ready else { return .unavailable }
        guard write != nil else { return .readOnly }
        let plan = recommendationUpdatePlan
        guard plan.available else { return .unavailable }
        guard let operations = plan.operations(selecting: keys), !operations.isEmpty else {
            return plan.changes.isEmpty ? .noChange : .unavailable
        }
        switch await apply(operations) {
        case .saved: return .applied
        case .conflict: return .conflict
        case .readOnly: return .readOnly
        case .unavailable: return .unavailable
        case .failed: return .failed
        }
    }

    /// Execute the single protected undo advertised for the current revision. The PATCH carries only
    /// `undo_grouped_adoption` and never a `preset_id`; a conflict refreshes the snapshot and is never replayed.
    @discardableResult
    public func undoProtectedChange() async -> ProtectedUndoOutcome {
        if status == .readOnly { return .readOnly }
        guard let document else { return .unavailable }
        guard status == .ready else { return .unavailable }
        guard write != nil else { return .readOnly }
        guard let undo = document.protectedUndo, undo.revision == document.layout.revision else { return .unavailable }
        switch await apply([.undoGroupedAdoption(UIPlacementUndoGroupedAdoption(revision: document.layout.revision))]) {
        case .saved: return .restored
        case .conflict: return .conflict
        case .readOnly: return .readOnly
        case .unavailable: return .unavailable
        case .failed: return .failed
        }
    }

    private func adoption(in region: UIPlacementRegion, editing id: UIPlacementID, document: Document) -> [UIPlacementOp] {
        let ids = region.defaultOrder.isEmpty ? [id] : region.defaultOrder
        let missing = ids.filter { entries[region.id]?[$0]?.requiresAdoption == true }
        guard !missing.isEmpty else { return [] }
        // Adopt the ordered region together. New IDs receive their recommended positions while existing IDs
        // keep the order already accepted by this device or inherited from a broader scope.
        let bindings = missing.map { UIPlacementConfirmation(target: target($0, in: region.id), leaf: .binding) }
        let order = region.defaultOrder.filter { entries[region.id]?[$0]?.requiresOrderAdoption == true }
            .map { UIPlacementConfirmation(target: target($0, in: region.id), leaf: .order) }
        return [.adoptRecommendation(UIPlacementAdoptRecommendation(
            revision: document.layout.revision, recommendationDigest: document.recommendation.digest, confirmed: bindings + order
        ))]
    }

    private func target(_ id: UIPlacementID, in region: UIPlacementRegionID) -> UIPlacementTarget {
        UIPlacementTarget(scope: UIPlacementScope(scope.rawValue), regionId: region, id: id)
    }

    /// Clears this device's choices while preserving the accepted bindings and the other scopes.
    public func restoreDefaults(in region: UIPlacementRegionID) async {
        guard status == .ready, let entries = entries[region] else { return }
        let generation = self.generation
        let operations: [UIPlacementOp] = entries.keys.sorted { $0.rawValue < $1.rawValue }.flatMap { id in
            let entry = entries[id]
            let target = target(id, in: region)
            var result: [UIPlacementOp] = []
            if entry?.hasOverride == true { result.append(.clearOverride(.init(target: target, leaf: .visibility))) }
            if entry?.hasVariantOverride == true { result.append(.clearOverride(.init(target: target, leaf: .entryVariant))) }
            if entry?.hasOrderOverride == true { result.append(.clearOverride(.init(target: target, leaf: .order))) }
            return result
        }
        // The protocol accepts 64 operations per PATCH. Saved prompt libraries may be larger.
        let limit = 64
        for start in stride(from: 0, to: operations.count, by: limit) {
            await apply(Array(operations[start..<min(start + limit, operations.count)]))
            guard self.generation == generation, status == .ready, feedback == nil else { return }
        }
    }

    @discardableResult
    private func apply(_ operations: [UIPlacementOp], presetId: UIPlacementPresetID? = nil) async -> CommitOutcome {
        guard !operations.isEmpty, status == .ready, let write, let read, let document else { return .unavailable }
        let generation = self.generation
        let patch = UIPlacementPatch(owner: document.layout.owner, revision: document.layout.revision,
                                     operations: operations, presetId: presetId)
        feedback = nil
        status = .saving
        let task = Task { () -> CommitOutcome in
            let outcome = await commit(patch, recommendation: document.recommendation, generation: generation,
                                       read: read, write: write)
            if generation == self.generation { save = nil }
            return outcome
        }
        save = task
        return await task.value
    }

    private func commit(_ patch: UIPlacementPatch, recommendation: UIPlacementRecommendation, generation: Int,
                        read: Read, write: Write) async -> CommitOutcome {
        let outcome: CommitOutcome
        do {
            try Task.checkCancellation()
            let data = try await write(patch)
            let answer = try await snapshot(data, for: patch.owner, using: recommendation)
            guard generation == self.generation, !Task.isCancelled else { return .unavailable }
            install(answer)
            status = .ready
            outcome = .saved
        } catch {
            guard generation == self.generation, !Task.isCancelled else { return .unavailable }
            if let failure = error as? HTTPFailure, failure.requiresReread {
                // Write conflicts require a fresh GET, followed by another explicit choice from the user.
                pendingRevision = nil
                readAfterSave = false
                do {
                    let data = try await read()
                    let answer = try await snapshot(data, for: patch.owner)
                    guard generation == self.generation, !Task.isCancelled else { return .unavailable }
                    install(answer)
                    status = .ready
                    feedback = .conflict
                } catch {
                    guard generation == self.generation, !Task.isCancelled else { return .unavailable }
                    status = Self.readFailure(error)
                }
                outcome = .conflict
            } else if let failure = error as? HTTPFailure, [403, 404, 405, 503].contains(failure.status) {
                status = Self.readFailure(failure)
                outcome = failure.status == 403 ? .readOnly : .unavailable
            } else {
                status = .ready
                feedback = .saveFailed
                outcome = .failed
            }
        }
        let revision = pendingRevision
        let needsRead = readAfterSave || (revision != nil && revision != self.document?.layout.revision)
        pendingRevision = nil
        readAfterSave = false
        if needsRead { reread() }
        return outcome
    }

    @discardableResult
    private func reread() -> Task<Void, Never>? {
        guard let owner, let read else { return nil }
        refresh?.cancel()
        status = .loading
        let task = Task { [weak self] in
            do {
                try Task.checkCancellation()
                let data = try await read()
                guard let self else { return }
                let answer = try await self.snapshot(data, for: owner)
                try Task.checkCancellation()
                self.install(answer)
                self.status = .ready
            } catch {
                guard !Task.isCancelled else { return }
                self?.status = Self.readFailure(error)
            }
        }
        refresh = task
        return task
    }

    private static func readFailure(_ error: Error) -> Status {
        switch (error as? HTTPFailure)?.status {
        case 403: .readOnly
        case 404, 405: .legacyHub
        default: .unavailable
        }
    }

    private func install(_ answer: Snapshot?) {
        document = answer?.document
        entries = answer?.entries ?? [:]
        let presets = answer?.document.recommendation.presets ?? []
        let presetsChanged = self.presets != presets
        if presetsChanged { self.presets = presets }
        let undoChanged = protectedUndo != answer?.document.protectedUndo
        if undoChanged { protectedUndo = answer?.document.protectedUndo }
        let nextPlan = answer.map {
            UIPlacementProjection.planRecommendationUpdate(
                layout: $0.document.layout, recommendation: $0.document.recommendation,
                scope: scope, regions: regions, entryPresentation: entryPresentation)
        } ?? UIPlacementRecommendationPlan(
            available: false, scope: UIPlacementScope(scope.rawValue), revision: UIPlacementRevision(""))
        let planChanged = recommendationUpdatePlan != nextPlan
        if planChanged { recommendationUpdatePlan = nextPlan }
        let value = answer?.projections ?? [:]
        if value != projections {
            projections = value
            onProjectionChanged?()
        }
        if presetsChanged || undoChanged || planChanged { onEditorChanged?() }
    }

    private struct Document: Decodable, Sendable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
        let protectedUndo: UIPlacementProtectedUndo?

        init(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
             protectedUndo: UIPlacementProtectedUndo? = nil) {
            self.layout = layout
            self.recommendation = recommendation
            // A stale marker never binds to a different revision.
            self.protectedUndo = protectedUndo.flatMap { $0.revision == layout.revision ? $0 : nil }
        }

        enum CodingKeys: String, CodingKey {
            case layout
            case recommendation
            case protectedUndo = "protected_undo"
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            let layout = try c.decode(UIPlacementLayout.self, forKey: .layout)
            let recommendation = try c.decode(UIPlacementRecommendation.self, forKey: .recommendation)
            let protectedUndo: UIPlacementProtectedUndo? = try? c.decodeIfPresent(UIPlacementProtectedUndo.self, forKey: .protectedUndo)
            self.init(layout: layout, recommendation: recommendation, protectedUndo: protectedUndo)
        }
    }

    private struct Snapshot: Sendable {
        let document: Document
        let projections: [UIPlacementRegionID: UIPlacementProjection]
        let entries: [UIPlacementRegionID: [UIPlacementID: UIPlacementProjection.EditEntry]]
    }

    private func snapshot(_ data: Data, for owner: UIPlacementOwnerRef,
                          using recommendation: UIPlacementRecommendation? = nil) async throws -> Snapshot {
        try await Self.decode(data, for: owner, using: recommendation, scope: scope, regions: regions,
                              entryPresentation: entryPresentation)
    }

    @concurrent private static func decode(_ data: Data, for owner: UIPlacementOwnerRef,
                                           using recommendation: UIPlacementRecommendation?, scope: AppleUIPlacementScope,
                                           regions: [UIPlacementRegion], entryPresentation: Bool) async throws -> Snapshot {
        let document: Document
        if let recommendation {
            let receipt = try JSON.decoder.decode(UIPlacementReceipt.self, from: data)
            document = Document(layout: receipt.layout, recommendation: recommendation,
                                protectedUndo: receipt.protectedUndo)
        } else {
            document = try JSON.decoder.decode(Document.self, from: data)
        }
        guard document.layout.owner == owner, !document.layout.revision.rawValue.isEmpty else {
            throw CocoaError(.coderInvalidValue)
        }
        var projections: [UIPlacementRegionID: UIPlacementProjection] = [:]
        var entries: [UIPlacementRegionID: [UIPlacementID: UIPlacementProjection.EditEntry]] = [:]
        for region in regions {
            let projection = UIPlacementProjection(layout: document.layout, recommendation: document.recommendation,
                                                   scope: scope, region: region, entryPresentation: entryPresentation)
            projections[region.id] = projection
            entries[region.id] = projection.editEntries(layout: document.layout, recommendation: document.recommendation,
                                                        scope: scope, region: region)
        }
        return Snapshot(document: document, projections: projections, entries: entries)
    }
}
