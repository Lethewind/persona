import Foundation
import PersonaModuleAPI
import PersonaWire
import Testing

@MainActor struct CompactFocusPresetHostTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout"))
    private let global = UIPlacementScope("global")
    private let header = UIPlacementRegionID("core/conversation.header")
    private let chrome = UIPlacementRegionID("core/conversation.chrome")
    private let process = UIPlacementRegionID("core/message.process-blocks")
    private let sidebarConversations = UIPlacementRegionID("core/navigation.sidebar-conversations")
    private let sidebarAgents = UIPlacementRegionID("core/navigation.sidebar-agents")
    private let files = UIPlacementID("core/conversation.files")
    private let newChat = UIPlacementID("core/conversation.new-chat")
    private let relationBar = UIPlacementID("core/conversation.relation-bar")
    private let topicsBar = UIPlacementID("core/conversation.topics-bar")
    private let goalBar = UIPlacementID("core/conversation.goal-bar")
    private let background = UIPlacementID("core/message.background-activity")
    private let statusCounts = UIPlacementID("core/navigation.conversation-status-counts")
    private let rowMachine = UIPlacementID("core/navigation.conversation-row-machine")
    private let origin = UIPlacementID("core/navigation.conversation-row-origin")
    private let secondaryHints = UIPlacementID("core/navigation.conversation-row-secondary-hints")
    private let hoverCard = UIPlacementID("core/navigation.conversation-hover-card")
    private let agentsCounts = UIPlacementID("core/navigation.sidebar-agents-counts")
    private let pinnedChip = UIPlacementID("core/navigation.sidebar-agents-pinned-chip")
    private let directionBadge = UIPlacementID("core/navigation.conversation-row-direction-badge")

    @Test(arguments: AppleUIPlacementScope.allCases)
    func compactFocusAppliesThroughTheCanonicalAppleReaderAndUndoesInOneStep(scope: AppleUIPlacementScope) async throws {
        let clientScope = UIPlacementScope(scope.rawValue)
        let recommendation = UIPlacementRecommendation(digest: "digest-p1", baseline: recommendationBaseline,
                                                       presets: [compactFocus])
        let initialLayout = layout(backgroundVisibility: .pinned)
        let reader = AppleShellPlacements.makeReader(for: scope)
        var patches: [UIPlacementPatch] = []
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            if patch.operations.first?.op == "undo_grouped_adoption" {
                var restored = initialLayout
                restored.revision = UIPlacementRevision("rev-3")
                return try JSON.encoder.encode(UIPlacementReceipt(layout: restored))
            }
            let applied = applying(patch, to: initialLayout, revision: "rev-2")
            let undo = UIPlacementProtectedUndo(revision: UIPlacementRevision("rev-2"),
                                                scopes: [clientScope, global], presetId: .compactFocus)
            return try JSON.encoder.encode(UIPlacementReceipt(layout: applied, protectedUndo: undo))
        }) {
            try JSON.encoder.encode(State(layout: initialLayout, recommendation: recommendation))
        }?.value

        let processRegion = MessageProcessBlock.regionID
        let before = MessageProcessLayout(reader.projection(in: processRegion), on: scope)
        #expect(before.foldsBackgroundActivity == false)
        #expect(reader.protectedUndo == nil)
        #expect(reader.presets.map(\.id) == [.compactFocus])

        let plan = reader.planPresetApply()
        #expect(plan.available)
        #expect(plan.scope == clientScope)
        #expect(plan.operations.count == 5)
        #expect(plan.globalChangeCount == 1)
        #expect(plan.changes.contains { $0.regionId == sidebarConversations && $0.leaf == .limit })
        #expect(!plan.changes.contains { $0.regionId == chrome || $0.regionId == sidebarAgents })

        #expect(await reader.applyPreset() == .applied)
        #expect(patches.count == 1)
        let patch = try #require(patches.first)
        #expect(patch.owner == owner)
        #expect(patch.revision == UIPlacementRevision("rev-1"))
        #expect(patch.presetId == .compactFocus)
        #expect(patch.operations == plan.operations)
        #expect(patch.operations.contains(.setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: global, regionId: process, id: background), visibility: .hidden))))
        #expect(patch.operations.contains(.setLimit(UIPlacementSetLimit(
            target: UIPlacementTarget(scope: clientScope, regionId: header), limit: 2))))
        #expect(patch.operations.contains(.setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: clientScope, regionId: header, id: files), visibility: .more))))
        #expect(patch.operations.contains(.setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: clientScope, regionId: header, id: newChat), visibility: .more))))
        #expect(patch.operations.contains(.setLimit(UIPlacementSetLimit(
            target: UIPlacementTarget(scope: clientScope, regionId: sidebarConversations), limit: 3))))
        for op in patch.operations where op.op == "set_visibility" {
            if case .setVisibility(let change) = op {
                #expect(change.target.id == background ? change.target.scope == global : change.target.scope == clientScope)
            }
        }

        #expect(reader.protectedUndo?.revision == UIPlacementRevision("rev-2"))
        #expect(reader.protectedUndo?.presetId == .compactFocus)
        #expect(reader.protectedUndo?.scopes == [clientScope, global])
        #expect(MessageProcessLayout(reader.projection(in: processRegion), on: scope).foldsBackgroundActivity == true)
        #expect(reader.projection?.visibility(of: files) == .more)
        #expect(reader.projection?.visibility(of: newChat) == .more)
        #expect(reader.projection?.limit == 2)
        // Applying the same preset against the refreshed snapshot is a no-op without a PATCH.
        #expect(reader.planPresetApply().operations.isEmpty)
        #expect(await reader.applyPreset() == .noChange)
        #expect(patches.count == 1)

        #expect(await reader.undoProtectedChange() == .restored)
        #expect(patches.count == 2)
        let undoPatch = try #require(patches.last)
        #expect(undoPatch.revision == UIPlacementRevision("rev-2"))
        #expect(undoPatch.presetId == nil)
        #expect(undoPatch.operations == [.undoGroupedAdoption(
            UIPlacementUndoGroupedAdoption(revision: UIPlacementRevision("rev-2")))])
        #expect(reader.protectedUndo == nil)
        #expect(MessageProcessLayout(reader.projection(in: processRegion), on: scope).foldsBackgroundActivity == false)
        #expect(reader.projection?.visibility(of: files) == .pinned)
        #expect(reader.projection?.visibility(of: newChat) == .pinned)
        #expect(reader.projection?.limit == 4)
    }

    @Test(arguments: AppleUIPlacementScope.allCases)
    func compactFocusClearsShadowingNarrowBackgroundOverrideAndUndoes(scope: AppleUIPlacementScope) async throws {
        let clientScope = UIPlacementScope(scope.rawValue)
        let recommendation = UIPlacementRecommendation(digest: "digest-p1", baseline: recommendationBaseline,
                                                       presets: [compactFocus])
        var initial = layout(backgroundVisibility: .hidden)
        initial.overrides = [
            UIPlacementBucket(scope: clientScope, regionId: process,
                              entries: [UIPlacementEntry(id: background, visibility: .pinned)])
        ]
        var patches: [UIPlacementPatch] = []
        let reader = AppleShellPlacements.makeReader(for: scope)
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            if patch.operations.first?.op == "undo_grouped_adoption" {
                var restored = initial
                restored.revision = UIPlacementRevision("rev-3")
                return try JSON.encoder.encode(UIPlacementReceipt(layout: restored))
            }
            let applied = applying(patch, to: initial, revision: "rev-2")
            let undo = UIPlacementProtectedUndo(revision: UIPlacementRevision("rev-2"),
                                                scopes: [global, clientScope], presetId: .compactFocus)
            return try JSON.encoder.encode(UIPlacementReceipt(layout: applied, protectedUndo: undo))
        }) {
            try JSON.encoder.encode(State(layout: initial, recommendation: recommendation))
        }?.value

        let processRegion = MessageProcessBlock.regionID
        #expect(MessageProcessLayout(reader.projection(in: processRegion), on: scope).foldsBackgroundActivity == false)
        let plan = reader.planPresetApply()
        #expect(plan.available)
        #expect(plan.operations.contains(.setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: global, regionId: process, id: background), visibility: .hidden))))
        #expect(plan.operations.contains(.clearOverride(UIPlacementClearOverride(
            target: UIPlacementTarget(scope: clientScope, regionId: process, id: background), leaf: .visibility))))

        #expect(await reader.applyPreset() == .applied)
        #expect(patches.count == 1)
        #expect(patches.first?.presetId == .compactFocus)
        #expect(patches.first?.operations == plan.operations)
        #expect(reader.protectedUndo?.presetId == .compactFocus)
        #expect(MessageProcessLayout(reader.projection(in: processRegion), on: scope).foldsBackgroundActivity == true)

        #expect(await reader.undoProtectedChange() == .restored)
        #expect(patches.count == 2)
        #expect(patches.last?.presetId == nil)
        #expect(reader.protectedUndo == nil)
        #expect(MessageProcessLayout(reader.projection(in: processRegion), on: scope).foldsBackgroundActivity == false)
    }

    private var hello: UIPlacementHello {
        UIPlacementHello(features: [UIPlacementHello.feature], owner: owner)
    }

    private var compactFocus: UIPlacementPreset {
        UIPlacementPreset(id: .compactFocus, overrides: [
            UIPlacementBucket(scope: global, regionId: header, entries: [
                UIPlacementEntry(id: files, visibility: .more),
                UIPlacementEntry(id: newChat, visibility: .more)
            ], limit: 2),
            UIPlacementBucket(scope: global, regionId: chrome, entries: [
                UIPlacementEntry(id: relationBar, visibility: .hidden),
                UIPlacementEntry(id: topicsBar, visibility: .hidden),
                UIPlacementEntry(id: goalBar, visibility: .hidden)
            ]),
            UIPlacementBucket(scope: global, regionId: process, entries: [
                UIPlacementEntry(id: background, visibility: .hidden)
            ]),
            UIPlacementBucket(scope: global, regionId: sidebarConversations, entries: [
                UIPlacementEntry(id: statusCounts, visibility: .hidden),
                UIPlacementEntry(id: rowMachine, visibility: .hidden),
                UIPlacementEntry(id: origin, visibility: .hidden),
                UIPlacementEntry(id: secondaryHints, visibility: .hidden),
                UIPlacementEntry(id: hoverCard, visibility: .hidden)
            ], limit: 3),
            UIPlacementBucket(scope: global, regionId: sidebarAgents, entries: [
                UIPlacementEntry(id: agentsCounts, visibility: .hidden),
                UIPlacementEntry(id: pinnedChip, visibility: .hidden)
            ])
        ])
    }

    private var recommendationBaseline: [UIPlacementBucket] {
        let allHosts = ["web", "ios", "macos"]
        let processEntries: [UIPlacementEntry] = [
            hosted(background, .hidden, hosts: allHosts),
            hosted(UIPlacementID("core/message.thinking-block"), .pinned, hosts: allHosts),
            hosted(UIPlacementID("core/message.work-steps"), .pinned, hosts: allHosts),
            hosted(UIPlacementID("core/message.answer-body"), .pinned, hosts: allHosts),
            hosted(UIPlacementID("core/message.turn-changes"), .pinned, hosts: allHosts)
        ]
        return [
            UIPlacementBucket(scope: global, regionId: header, entries: [
                hosted(files, .pinned, hosts: allHosts),
                hosted(newChat, .pinned, hosts: allHosts)
            ], limit: 4),
            UIPlacementBucket(scope: global, regionId: chrome, entries: [
                hosted(relationBar, .pinned, hosts: ["web"]),
                hosted(topicsBar, .pinned, hosts: ["web"]),
                hosted(goalBar, .pinned, hosts: ["web"])
            ]),
            UIPlacementBucket(scope: global, regionId: process, entries: processEntries),
            UIPlacementBucket(scope: global, regionId: sidebarConversations, entries: [
                hosted(directionBadge, .hidden, hosts: allHosts),
                hosted(statusCounts, .pinned, hosts: ["web"]),
                hosted(rowMachine, .pinned, hosts: ["web"]),
                hosted(origin, .pinned, hosts: ["web"]),
                hosted(secondaryHints, .pinned, hosts: ["web"]),
                hosted(hoverCard, .pinned, hosts: ["web"])
            ], limit: 5),
            UIPlacementBucket(scope: global, regionId: sidebarAgents, entries: [
                hosted(agentsCounts, .pinned, hosts: ["web"]),
                hosted(pinnedChip, .pinned, hosts: ["web"])
            ])
        ]
    }

    private func layout(backgroundVisibility: UIPlacementVisibility) -> UIPlacementLayout {
        let allHosts = ["web", "ios", "macos"]
        let baseline = [
            UIPlacementBucket(scope: global, regionId: header, entries: [
                hosted(files, .pinned, hosts: allHosts),
                hosted(newChat, .pinned, hosts: allHosts)
            ], limit: 4),
            UIPlacementBucket(scope: global, regionId: process, entries: [
                hosted(background, backgroundVisibility, hosts: allHosts),
                hosted(UIPlacementID("core/message.thinking-block"), .pinned, hosts: allHosts),
                hosted(UIPlacementID("core/message.work-steps"), .pinned, hosts: allHosts),
                hosted(UIPlacementID("core/message.answer-body"), .pinned, hosts: allHosts),
                hosted(UIPlacementID("core/message.turn-changes"), .pinned, hosts: allHosts)
            ]),
            UIPlacementBucket(scope: global, regionId: sidebarConversations, entries: [
                hosted(directionBadge, .hidden, hosts: allHosts)
            ], limit: 5)
        ]
        return UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"),
                                 baseline: baseline, overrides: [])
    }

    private func hosted(_ id: UIPlacementID, _ visibility: UIPlacementVisibility,
                        hosts: [String]) -> UIPlacementEntry {
        UIPlacementEntry(id: id, binding: UIPlacementBinding(hosts: hosts), visibility: visibility)
    }

    private func applying(_ patch: UIPlacementPatch, to layout: UIPlacementLayout, revision: String) -> UIPlacementLayout {
        var result = layout
        result.revision = UIPlacementRevision(revision)
        for op in patch.operations {
            switch op {
            case .setVisibility(let change):
                guard let entryId = change.target.id else {
                    Issue.record("set_visibility target missing entry id")
                    continue
                }
                upsert(&result.overrides, scope: change.target.scope, regionId: change.target.regionId) { bucket in
                    var entries = bucket.entries ?? []
                    if let index = entries.firstIndex(where: { $0.id == entryId }) {
                        entries[index].visibility = change.visibility
                    } else {
                        entries.append(UIPlacementEntry(id: entryId, visibility: change.visibility))
                    }
                    bucket.entries = entries
                }
            case .setLimit(let change):
                upsert(&result.overrides, scope: change.target.scope, regionId: change.target.regionId) { bucket in
                    bucket.limit = change.limit
                }
            case .clearOverride(let change):
                guard let entryId = change.target.id, change.leaf == .visibility else {
                    Issue.record("Unexpected clear_override target")
                    continue
                }
                if let index = result.overrides.firstIndex(where: {
                    $0.scope == change.target.scope && $0.regionId == change.target.regionId
                }) {
                    var bucket = result.overrides[index]
                    var entries = bucket.entries ?? []
                    if let entryIndex = entries.firstIndex(where: { $0.id == entryId }) {
                        entries[entryIndex].visibility = nil
                    }
                    bucket.entries = entries
                    result.overrides[index] = bucket
                }
            default:
                Issue.record("Unexpected preset operation: \(op.op)")
            }
        }
        return result
    }

    private func upsert(_ buckets: inout [UIPlacementBucket], scope: UIPlacementScope,
                        regionId: UIPlacementRegionID, update: (inout UIPlacementBucket) -> Void) {
        if let index = buckets.firstIndex(where: { $0.scope == scope && $0.regionId == regionId }) {
            update(&buckets[index])
        } else {
            var bucket = UIPlacementBucket(scope: scope, regionId: regionId)
            update(&bucket)
            buckets.append(bucket)
        }
    }

    private struct State: Encodable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
    }
}
