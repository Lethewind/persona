import Foundation
import PersonaModuleAPI
import PersonaWire
import Testing

@MainActor struct RecommendationUpdateHostTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout"))
    private let global = UIPlacementScope("global")

    @Test(arguments: AppleUIPlacementScope.allCases)
    func recommendationUpdateUsesTheCanonicalHostRegionsForEachScope(scope: AppleUIPlacementScope) async throws {
        let fixture = makeFixture()
        let clientScope = UIPlacementScope(scope.rawValue)
        let reader = AppleShellPlacements.makeReader(for: scope)
        await reader.hello(hello, write: { patch in
            Issue.record("Unexpected write \(patch.operations.map(\.op))")
            return Data()
        }) {
            try JSON.encoder.encode(State(layout: fixture.layout, recommendation: fixture.recommendation))
        }?.value

        let plan = reader.recommendationUpdatePlan
        #expect(plan.available)
        #expect(plan.scope == clientScope)
        let ids = Set(plan.changes.map(\.id))
        #expect(ids.contains("core/conversation.header:core/conversation.terminal:visibility"))
        #expect(ids.contains("core/message.process-blocks:core/message.background-activity:visibility"))
        #expect(ids.contains("core/navigation.sidebar-conversations:core/navigation.conversation-row-direction-badge:visibility"))
        #expect(!ids.contains { $0.contains("core/message.answer-body") })
        if scope == .mac {
            #expect(!ids.contains { $0.contains("core/conversation.files") })
            #expect(!ids.contains { $0.contains("core/composer.model") })
        } else {
            #expect(ids.contains("core/conversation.header:core/conversation.files:visibility"))
            #expect(ids.contains("core/composer.actions:core/composer.model:entry_variant"))
        }
        let terminal = try #require(plan.changes.first { $0.id == "core/conversation.header:core/conversation.terminal:visibility" })
        #expect(terminal.overwritesUserOverride == (scope == .iPhone))
        #expect(terminal.defaultSelected == (scope != .iPhone))
        #expect(plan.defaultSelection.contains(terminal.id) == (scope != .iPhone))
        if scope != .mac {
            let batch = try #require(plan.operations(selecting: Set(plan.changes.map(\.id))))
            #expect(batch.first?.op == "adopt_recommendation")
            #expect(batch.contains(.clearOverride(UIPlacementClearOverride(
                target: UIPlacementTarget(scope: clientScope, regionId: ConversationHeaderPlacement.region.id,
                                          id: ConversationHeaderPlacement.terminal.id), leaf: .visibility)))
                == (scope == .iPhone))
        }
    }

    @Test func recommendationUpdateAppliesAtomicallyAndUndoesThroughTheProtectedUndo() async throws {
        let fixture = makeFixture()
        let reader = AppleShellPlacements.makeReader(for: .iPhone)
        var patches: [UIPlacementPatch] = []
        let undo = UIPlacementProtectedUndo(revision: UIPlacementRevision("rev-2"),
                                            scopes: [UIPlacementScope(AppleUIPlacementScope.iPhone.rawValue)])
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            if patch.operations.first?.op == "undo_grouped_adoption" {
                var restored = fixture.layout
                restored.revision = UIPlacementRevision("rev-3")
                return try JSON.encoder.encode(UIPlacementReceipt(layout: restored))
            }
            var applied = fixture.layout
            applied.revision = UIPlacementRevision("rev-2")
            applied.overrides = []
            return try JSON.encoder.encode(UIPlacementReceipt(layout: applied, protectedUndo: undo))
        }) {
            try JSON.encoder.encode(State(layout: fixture.layout, recommendation: fixture.recommendation))
        }?.value

        let plan = reader.recommendationUpdatePlan
        let selected = Set(plan.changes.map(\.id))
        let operations = try #require(plan.operations(selecting: selected))
        #expect(await reader.applyRecommendationUpdate(selecting: selected) == .applied)
        #expect(patches.count == 1)
        let patch = try #require(patches.first)
        #expect(patch.presetId == nil)
        #expect(patch.operations == operations)
        #expect(reader.protectedUndo == undo)

        #expect(await reader.undoProtectedChange() == .restored)
        #expect(patches.count == 2)
        #expect(patches.last?.presetId == nil)
        #expect(patches.last?.operations == [.undoGroupedAdoption(
            UIPlacementUndoGroupedAdoption(revision: UIPlacementRevision("rev-2")))])
        #expect(reader.protectedUndo == nil)
    }

    private var hello: UIPlacementHello {
        UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature], owner: owner)
    }

    private struct Fixture {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
    }

    private struct State: Encodable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
    }

    private func hosted(_ id: UIPlacementID, _ visibility: UIPlacementVisibility,
                        hosts: [String] = ["web", "ios", "macos"]) -> UIPlacementEntry {
        UIPlacementEntry(id: id, binding: UIPlacementBinding(hosts: hosts), visibility: visibility)
    }

    private func makeFixture() -> Fixture {
        let header = ConversationHeaderPlacement.region.id
        let process = MessageProcessBlock.regionID
        let sidebar = SecondaryPlacementRegion.sidebarConversations.id
        let composer = ComposerActionPlacement.region.id
        let terminal = ConversationHeaderPlacement.terminal.id
        let files = ConversationHeaderPlacement.files.id
        let background = MessageProcessBlock.backgroundActivity.id
        let answer = MessageProcessBlock.answer.id
        let directionBadge = SidebarConversationPlacement.directionBadge.id
        let model = ComposerActionPlacement.model.id

        let layout = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [
                UIPlacementBucket(scope: global, regionId: header, entries: [
                    hosted(terminal, .more), hosted(files, .hidden, hosts: ["ios"]),
                ]),
                UIPlacementBucket(scope: global, regionId: process, entries: [
                    hosted(background, .pinned), hosted(answer, .pinned),
                ]),
                UIPlacementBucket(scope: global, regionId: sidebar, entries: [
                    hosted(directionBadge, .hidden) as UIPlacementEntry,
                ]),
                UIPlacementBucket(scope: global, regionId: composer, entries: [
                    UIPlacementEntry(id: model, binding: UIPlacementBinding(hosts: ["ios"]),
                                     visibility: .pinned, variant: UIPlacementEntryVariantID("full")),
                ]),
            ],
            overrides: [
                UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: header, entries: [
                    UIPlacementEntry(id: terminal, visibility: .more),
                ]),
            ])
        let recommendation = UIPlacementRecommendation(
            digest: "digest-host",
            baseline: [
                UIPlacementBucket(scope: global, regionId: header, entries: [
                    hosted(terminal, .pinned), hosted(files, .pinned, hosts: ["ios"]),
                ]),
                UIPlacementBucket(scope: global, regionId: process, entries: [
                    hosted(background, .hidden), hosted(answer, .hidden),
                ]),
                UIPlacementBucket(scope: global, regionId: sidebar, entries: [
                    hosted(directionBadge, .pinned),
                ]),
                UIPlacementBucket(scope: global, regionId: composer, entries: [
                    UIPlacementEntry(id: model, binding: UIPlacementBinding(hosts: ["ios"]), visibility: .pinned,
                                     variant: UIPlacementEntryVariantID("compact")),
                ]),
            ],
            entryChoices: [
                UIPlacementEntryChoices(scope: UIPlacementScope("ios:compact"), regionId: composer, id: model,
                                        variants: [UIPlacementEntryVariantID("full"), UIPlacementEntryVariantID("compact")]),
                UIPlacementEntryChoices(scope: UIPlacementScope("ios:regular"), regionId: composer, id: model,
                                        variants: [UIPlacementEntryVariantID("full"), UIPlacementEntryVariantID("compact")]),
            ])
        return Fixture(layout: layout, recommendation: recommendation)
    }
}
