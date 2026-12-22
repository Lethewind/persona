import Foundation
import PersonaWire
import Testing

@MainActor struct UIPlacementRecommendationTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout"))
    private let clientScope = UIPlacementScope("ios:compact")
    private let header = UIPlacementRegionID("core/conversation.header")
    private let composer = UIPlacementRegionID("core/composer.actions")
    private let process = UIPlacementRegionID("core/message.process-blocks")
    private let rows = UIPlacementRegionID("core/navigation.sidebar-conversations")
    private let tasks = UIPlacementID("core/conversation.tasks")
    private let share = UIPlacementID("core/conversation.share")
    private let find = UIPlacementID("core/conversation.find")
    private let newChat = UIPlacementID("core/conversation.new-chat")
    private let model = UIPlacementID("core/composer.model")
    private let extra = UIPlacementID("core/composer.extra")
    private let background = UIPlacementID("core/message.background-activity")
    private let answer = UIPlacementID("core/message.answer-body")

    @Test func diffCoversLeavesProtectsOverridesAndBuildsAtomicBatchWithClears() throws {
        let layout = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [
                UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header, entries: [
                    hosted(tasks, .hidden), hosted(share, .pinned), hosted(find, .pinned, hosts: ["android"])
                ], limit: 5, variant: UIPlacementVariantID("default")),
            ],
            overrides: [
                UIPlacementBucket(scope: clientScope, regionId: header, entries: [
                    UIPlacementEntry(id: tasks, visibility: .hidden),
                    UIPlacementEntry(id: share, visibility: .pinned),
                ], limit: 6),
            ])
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: [
                UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header, entries: [
                    hosted(tasks, .pinned), hosted(share, .more), hosted(find, .more, hosts: ["android"]),
                    hosted(newChat, .more, hosts: ["ios"]),
                ], limit: 4, variant: UIPlacementVariantID("compact")),
            ])
        let region = UIPlacementRegion(
            id: header, entries: [tasks, share, find, newChat],
            variants: [UIPlacementVariantID("default"), UIPlacementVariantID("compact")])
        let plan = UIPlacementProjection.planRecommendationUpdate(
            layout: layout, recommendation: recommendation, scope: .iPhone, regions: [region])

        #expect(plan.available)
        #expect(plan.scope == clientScope)
        #expect(plan.revision == UIPlacementRevision("rev-1"))
        #expect(plan.recommendationDigest == "digest-1")
        #expect(plan.changes.map(\.id) == [
            "\(header):\(tasks):visibility",
            "\(header):\(share):visibility",
            "\(header):\(newChat):binding",
            "\(header)::limit",
            "\(header)::variant",
        ])
        #expect(plan.safeCount == 2)
        #expect(plan.overrideCount == 3)
        #expect(plan.defaultSelection == Set(["\(header):\(newChat):binding", "\(header)::variant"]))

        let tasksChange = try #require(plan.changes.first { $0.entryId == tasks })
        #expect(tasksChange.currentValue == .visibility(.hidden))
        #expect(tasksChange.recommendedValue == .visibility(.pinned))
        #expect(tasksChange.overwritesUserOverride)
        #expect(!tasksChange.defaultSelected)
        #expect(!plan.changes.contains { $0.entryId == find })

        let binding = try #require(plan.changes.first { $0.entryId == newChat })
        #expect(binding.leaf == .binding)
        #expect(binding.currentValue == nil)
        #expect(binding.recommendedValue == .visibility(.more))
        #expect(!binding.overwritesUserOverride)
        #expect(binding.confirmations == [UIPlacementConfirmation(
            target: UIPlacementTarget(scope: clientScope, regionId: header, id: newChat), leaf: .binding)])

        let limit = try #require(plan.changes.first { $0.leaf == .limit })
        #expect(limit.currentValue == .limit(6))
        #expect(limit.recommendedValue == .limit(4))
        #expect(limit.overwritesUserOverride)
        let variant = try #require(plan.changes.first { $0.leaf == .variant })
        #expect(variant.currentValue == .variant(UIPlacementVariantID("default")))
        #expect(variant.recommendedValue == .variant(UIPlacementVariantID("compact")))
        #expect(!variant.overwritesUserOverride)

        // Default selection keeps the person's overrides.
        let safeBatch = try #require(plan.operations(selecting: plan.defaultSelection))
        #expect(safeBatch == [
            .adoptRecommendation(UIPlacementAdoptRecommendation(
                revision: UIPlacementRevision("rev-1"), recommendationDigest: "digest-1",
                confirmed: [
                    UIPlacementConfirmation(
                        target: UIPlacementTarget(scope: clientScope, regionId: header, id: newChat), leaf: .binding),
                    UIPlacementConfirmation(
                        target: UIPlacementTarget(scope: clientScope, regionId: header), leaf: .variant),
                ]))
        ])

        // Explicitly selecting overrides appends clear_override immediately after adopt_recommendation, never for binding.
        let all = Set(plan.changes.map(\.id))
        let allBatch = try #require(plan.operations(selecting: all))
        #expect(allBatch.count == 4)
        guard case .adoptRecommendation(let adoption) = allBatch[0] else {
            Issue.record("first op must be adopt_recommendation")
            return
        }
        #expect(adoption.revision == UIPlacementRevision("rev-1"))
        #expect(adoption.recommendationDigest == "digest-1")
        #expect(adoption.confirmed.map(\.leaf) == [.visibility, .visibility, .binding, .limit, .variant])
        #expect(allBatch[1] == .clearOverride(UIPlacementClearOverride(
            target: UIPlacementTarget(scope: clientScope, regionId: header, id: tasks), leaf: .visibility)))
        #expect(allBatch[2] == .clearOverride(UIPlacementClearOverride(
            target: UIPlacementTarget(scope: clientScope, regionId: header, id: share), leaf: .visibility)))
        #expect(allBatch[3] == .clearOverride(UIPlacementClearOverride(
            target: UIPlacementTarget(scope: clientScope, regionId: header), leaf: .limit)))
        #expect(plan.operations(selecting: []) == nil)
    }

    @Test func ancestorOverridesMaskLeavesThatTheClientScopeCannotChange() throws {
        let layout = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header, entries: [
                hosted(tasks, .pinned), hosted(share, .pinned),
            ])],
            overrides: [
                UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header, entries: [
                    UIPlacementEntry(id: share, visibility: .hidden),
                ]),
            ])
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header, entries: [
                hosted(tasks, .more), hosted(share, .pinned),
            ])])
        let region = UIPlacementRegion(id: header, entries: [tasks, share])
        let plan = UIPlacementProjection.planRecommendationUpdate(
            layout: layout, recommendation: recommendation, scope: .iPhone, regions: [region])
        #expect(plan.changes.map(\.entryId) == [tasks])
        #expect(plan.changes.first?.currentValue == .visibility(.pinned))
        #expect(plan.changes.first?.recommendedValue == .visibility(.more))
        #expect(plan.changes.first?.overwritesUserOverride == false)
    }

    @Test func plansPresentationLeavesOnlyWhenNegotiatedAndFoldsThemIntoBindingAdoption() throws {
        let layout = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: composer, entries: [
                hosted(model, .pinned),
            ])],
            overrides: [
                UIPlacementBucket(scope: clientScope, regionId: composer, entries: [
                    UIPlacementEntry(id: model, slot: UIPlacementSlotID("bottom-bar")),
                ]),
            ])
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: composer, entries: [
                UIPlacementEntry(id: model, binding: UIPlacementBinding(hosts: ["ios"]), visibility: .pinned,
                                 slot: UIPlacementSlotID("in-composer"), variant: UIPlacementEntryVariantID("compact")),
                UIPlacementEntry(id: extra, binding: UIPlacementBinding(hosts: ["ios"]), visibility: .more,
                                 slot: UIPlacementSlotID("bottom-bar"), variant: UIPlacementEntryVariantID("full")),
            ])],
            entryChoices: [
                UIPlacementEntryChoices(scope: clientScope, regionId: composer, id: model,
                                        slots: [UIPlacementSlotID("in-composer"), UIPlacementSlotID("bottom-bar")],
                                        variants: [UIPlacementEntryVariantID("full"), UIPlacementEntryVariantID("compact")]),
                UIPlacementEntryChoices(scope: UIPlacementScope("global"), regionId: composer, id: extra,
                                        slots: [UIPlacementSlotID("bottom-bar")], variants: [UIPlacementEntryVariantID("full")]),
            ])
        let region = UIPlacementRegion(
            id: composer, entries: [model, extra],
            entryVariants: [model: [UIPlacementEntryVariantID("full"), UIPlacementEntryVariantID("compact")],
                            extra: [UIPlacementEntryVariantID("full")]])

        let unified = UIPlacementProjection.planRecommendationUpdate(
            layout: layout, recommendation: recommendation, scope: .iPhone, regions: [region],
            entryPresentation: true)
        #expect(unified.changes.map(\.id) == [
            "\(composer):\(model):slot",
            "\(composer):\(model):entry_variant",
            "\(composer):\(extra):binding",
        ])
        let binding = try #require(unified.changes.first { $0.leaf == .binding })
        #expect(binding.confirmations.map(\.leaf) == [.binding, .slot, .entryVariant])
        #expect(binding.recommendedValue == .visibility(.more))
        let slot = try #require(unified.changes.first { $0.leaf == .slot })
        #expect(slot.currentValue == .slot(UIPlacementSlotID("bottom-bar")))
        #expect(slot.recommendedValue == .slot(UIPlacementSlotID("in-composer")))
        #expect(slot.overwritesUserOverride)
        let variant = try #require(unified.changes.first { $0.leaf == .entryVariant })
        #expect(variant.currentValue == nil)
        #expect(variant.recommendedValue == .entryVariant(UIPlacementEntryVariantID("compact")))
        #expect(!variant.overwritesUserOverride)

        let all = try #require(unified.operations(selecting: Set(unified.changes.map(\.id))))
        #expect(all[1] == .clearOverride(UIPlacementClearOverride(
            target: UIPlacementTarget(scope: clientScope, regionId: composer, id: model), leaf: .slot)))
        #expect(all.count == 2)

        let legacy = UIPlacementProjection.planRecommendationUpdate(
            layout: layout, recommendation: recommendation, scope: .iPhone, regions: [region],
            entryPresentation: false)
        #expect(legacy.changes.map(\.id) == ["\(composer):\(extra):binding"])
        #expect(legacy.changes.first?.confirmations.map(\.leaf) == [.binding])
    }

    @Test func skipsLockedVisibilityAndPlansRegionalIndentAndLimit() throws {
        let layout = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [
                UIPlacementBucket(scope: UIPlacementScope("global"), regionId: process, entries: [
                    hosted(background, .pinned), hosted(answer, .pinned),
                ]),
                UIPlacementBucket(scope: UIPlacementScope("global"), regionId: rows, entries: [
                    hosted(tasks, .pinned),
                ]),
            ],
            overrides: [
                UIPlacementBucket(scope: clientScope, regionId: rows,
                                  indent: UIPlacementIndent(headingUnits: 1)),
            ])
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: [
                UIPlacementBucket(scope: UIPlacementScope("global"), regionId: process, entries: [
                    hosted(background, .hidden), hosted(answer, .hidden),
                ]),
                UIPlacementBucket(scope: UIPlacementScope("global"), regionId: rows,
                                  indent: UIPlacementIndent(headingUnits: 2, rowUnits: 4, anchor: .dot)),
            ],
            indentChoices: [
                UIPlacementIndentChoices(
                    scope: clientScope, regionId: rows,
                    minHeadingUnits: 0, maxHeadingUnits: 4, defaultHeadingUnits: 3,
                    minRowUnits: 0, maxRowUnits: 8, defaultRowUnits: 6,
                    anchors: [.disclosure, .dot], defaultAnchor: .disclosure),
            ])
        let processRegion = UIPlacementRegion(
            id: process, defaultOrder: [background, answer], protectedEntries: [answer])
        let rowsRegion = UIPlacementRegion(id: rows, entries: [tasks])
        let plan = UIPlacementProjection.planRecommendationUpdate(
            layout: layout, recommendation: recommendation, scope: .iPhone,
            regions: [processRegion, rowsRegion])
        #expect(plan.changes.map(\.id) == [
            "\(process):\(background):visibility",
            "\(rows)::indent",
        ])
        #expect(plan.changes.first { $0.entryId == answer } == nil)
        let indent = try #require(plan.changes.first { $0.leaf == .indent })
        #expect(indent.currentValue == .indent(UIPlacementIndent(headingUnits: 1, rowUnits: 6, anchor: .disclosure)))
        #expect(indent.recommendedValue == .indent(UIPlacementIndent(headingUnits: 2, rowUnits: 4, anchor: .dot)))
        #expect(indent.overwritesUserOverride)
        let batch = try #require(plan.operations(selecting: Set(plan.changes.map(\.id))))
        #expect(batch.contains(.clearOverride(UIPlacementClearOverride(
            target: UIPlacementTarget(scope: clientScope, regionId: rows), leaf: .indent))))
    }

    @Test func plansOrderConfirmationsThatReachEveryFourItemPermutation() throws {
        let ids = ["a", "b", "c", "d"].map { UIPlacementID("core/conversation.\($0)") }
        let targetOrder = [ids[1], ids[3], ids[0], ids[2]]
        let region = UIPlacementRegion(id: header, entries: Set(ids))
        let permutations = allPermutations(ids)
        #expect(permutations.count == 24)
        for target in [targetOrder, ids] {
            let recommendation = UIPlacementRecommendation(
                digest: "digest-order",
                baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header,
                                             entries: target.map { hosted($0, .pinned) })])
            for current in permutations {
                let layout = UIPlacementLayout(
                    owner: owner, revision: UIPlacementRevision("rev-order"),
                    baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header,
                                                 entries: current.map { hosted($0, .pinned) })])
                let plan = UIPlacementProjection.planRecommendationUpdate(
                    layout: layout, recommendation: recommendation, scope: .iPhone, regions: [region])
                let orderIds = plan.changes.filter { $0.leaf == .order }.compactMap(\.entryId)
                let result = simulateServerOrderAdopt(current, recOrder: target, confirmed: orderIds)
                #expect(result == target, "permutation \(current.map(\.rawValue)) to \(target.map(\.rawValue))")
            }
        }
    }

    @Test func operationsRespectBatchAndConfirmationLimits() throws {
        let target = UIPlacementTarget(scope: clientScope, regionId: header, id: tasks)
        let confirmation = UIPlacementConfirmation(target: target, leaf: .visibility)
        func overwritingChange(_ index: Int) -> UIPlacementRecommendationChange {
            UIPlacementRecommendationChange(
                regionId: header, entryId: UIPlacementID("core/entry.\(index)"), leaf: .visibility,
                targetScope: clientScope,
                confirmations: [UIPlacementConfirmation(
                    target: UIPlacementTarget(scope: clientScope, regionId: header,
                                              id: UIPlacementID("core/entry.\(index)")), leaf: .visibility)],
                currentValue: .visibility(.pinned), recommendedValue: .visibility(.more),
                overwritesUserOverride: true)
        }
        // 63 clears plus the adoption is 64 operations.
        let allowed = UIPlacementRecommendationPlan(
            available: true, scope: clientScope, revision: UIPlacementRevision("rev"),
            recommendationDigest: "digest",
            regions: [UIPlacementRecommendationRegion(regionId: header,
                                                      changes: (0..<63).map(overwritingChange))])
        let allowedBatch = try #require(allowed.operations(selecting: Set(allowed.changes.map(\.id))))
        #expect(allowedBatch.count == 64)
        #expect(allowedBatch.dropFirst().allSatisfy { $0.op == "clear_override" })

        let tooManyOperations = UIPlacementRecommendationPlan(
            available: true, scope: clientScope, revision: UIPlacementRevision("rev"),
            recommendationDigest: "digest",
            regions: [UIPlacementRecommendationRegion(regionId: header,
                                                      changes: (0..<64).map(overwritingChange))])
        #expect(tooManyOperations.operations(selecting: Set(tooManyOperations.changes.map(\.id))) == nil)

        let limitChange = UIPlacementRecommendationChange(
            regionId: header, entryId: tasks, leaf: .binding, targetScope: clientScope,
            confirmations: Array(repeating: confirmation, count: 256),
            recommendedValue: .visibility(.pinned))
        let allowedConfirmations = UIPlacementRecommendationPlan(
            available: true, scope: clientScope, revision: UIPlacementRevision("rev"),
            recommendationDigest: "digest",
            regions: [UIPlacementRecommendationRegion(regionId: header, changes: [limitChange])])
        #expect(allowedConfirmations.operations(selecting: Set(allowedConfirmations.changes.map(\.id)))?.count == 1)
        let tooManyConfirmations = UIPlacementRecommendationChange(
            regionId: header, entryId: tasks, leaf: .binding, targetScope: clientScope,
            confirmations: Array(repeating: confirmation, count: 257),
            recommendedValue: .visibility(.pinned))
        let over = UIPlacementRecommendationPlan(
            available: true, scope: clientScope, revision: UIPlacementRevision("rev"),
            recommendationDigest: "digest",
            regions: [UIPlacementRecommendationRegion(regionId: header, changes: [tooManyConfirmations])])
        #expect(over.operations(selecting: Set(over.changes.map(\.id))) == nil)
        let unavailable = UIPlacementRecommendationPlan(
            available: false, scope: clientScope, revision: UIPlacementRevision(""),
            recommendationDigest: "digest",
            regions: [UIPlacementRecommendationRegion(regionId: header, changes: [limitChange])])
        #expect(unavailable.operations(selecting: Set(unavailable.changes.map(\.id))) == nil)
    }

    @Test func operationsClearEveryExplicitlySelectedOverriddenNonBindingLeaf() throws {
        let entryLeaves: [UIPlacementLeaf] = [.visibility, .order, .slot, .entryVariant]
        let regionLeaves: [UIPlacementLeaf] = [.limit, .variant, .indent]
        let entryTarget = UIPlacementTarget(scope: clientScope, regionId: header, id: tasks)
        let regionTarget = UIPlacementTarget(scope: clientScope, regionId: header)
        let entryChanges = entryLeaves.map { leaf in
            UIPlacementRecommendationChange(
                regionId: header, entryId: tasks, leaf: leaf, targetScope: clientScope,
                confirmations: [UIPlacementConfirmation(target: entryTarget, leaf: leaf)],
                recommendedValue: .visibility(.pinned), overwritesUserOverride: true)
        }
        let regionChanges = regionLeaves.map { leaf in
            UIPlacementRecommendationChange(
                regionId: header, leaf: leaf, targetScope: clientScope,
                confirmations: [UIPlacementConfirmation(target: regionTarget, leaf: leaf)],
                recommendedValue: .limit(1), overwritesUserOverride: true)
        }
        let binding = UIPlacementRecommendationChange(
            regionId: header, entryId: newChat, leaf: .binding, targetScope: clientScope,
            confirmations: [UIPlacementConfirmation(
                target: UIPlacementTarget(scope: clientScope, regionId: header, id: newChat), leaf: .binding)],
            recommendedValue: .visibility(.more))
        let plan = UIPlacementRecommendationPlan(
            available: true, scope: clientScope, revision: UIPlacementRevision("rev"),
            recommendationDigest: "digest",
            regions: [UIPlacementRecommendationRegion(regionId: header,
                                                      changes: entryChanges + regionChanges + [binding])])
        let batch = try #require(plan.operations(selecting: Set(plan.changes.map(\.id))))
        #expect(batch.count == 1 + entryLeaves.count + regionLeaves.count)
        guard case .adoptRecommendation(let adoption) = batch[0] else {
            Issue.record("first op must be adopt_recommendation")
            return
        }
        #expect(adoption.confirmed.map(\.leaf).count == entryLeaves.count + regionLeaves.count + 1)
        let clears = Array(batch.dropFirst())
        for (index, leaf) in entryLeaves.enumerated() {
            #expect(clears[index] == .clearOverride(UIPlacementClearOverride(target: entryTarget, leaf: leaf)))
        }
        for (index, leaf) in regionLeaves.enumerated() {
            #expect(clears[entryLeaves.count + index] == .clearOverride(
                UIPlacementClearOverride(target: regionTarget, leaf: leaf)))
        }
        // Binding is an adoption leaf, never an override clear.
        #expect(!clears.contains { if case .clearOverride(let op) = $0 { return op.leaf == .binding } else { return false } })
    }

    @Test func readerAppliesOneUntaggedBatchAndUndoesThroughTheProtectedUndo() async throws {
        let fixture = makeFixture()
        let reader = makeReader(scope: .iPhone, regions: [fixture.region])
        let plan = UIPlacementProjection.planRecommendationUpdate(
            layout: fixture.layout, recommendation: fixture.recommendation, scope: .iPhone,
            regions: [fixture.region])
        var patches: [UIPlacementPatch] = []
        let undo = UIPlacementProtectedUndo(revision: UIPlacementRevision("rev-2"),
                                            scopes: [clientScope], presetId: nil)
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
            applied.baseline = [UIPlacementBucket(
                scope: clientScope, regionId: header,
                entries: [hosted(tasks, .more), hosted(share, .pinned)])]
            return try JSON.encoder.encode(UIPlacementReceipt(layout: applied, protectedUndo: undo))
        }) {
            try JSON.encoder.encode(State(layout: fixture.layout, recommendation: fixture.recommendation))
        }?.value

        #expect(reader.recommendationUpdatePlan == plan)
        #expect(reader.planRecommendationUpdate() == plan)
        #expect(reader.protectedUndo == nil)
        let all = Set(plan.changes.map(\.id))
        let operations = try #require(plan.operations(selecting: all))
        #expect(await reader.applyRecommendationUpdate(selecting: all) == .applied)
        #expect(patches.count == 1)
        let patch = try #require(patches.first)
        #expect(patch.owner == owner)
        #expect(patch.revision == UIPlacementRevision("rev-1"))
        #expect(patch.presetId == nil)
        #expect(patch.operations == operations)
        let encoded = try JSON.encoder.encode(patch)
        let json = try #require(String(data: encoded, encoding: .utf8))
        #expect(!json.contains("preset_id"))
        #expect(reader.protectedUndo == undo)
        #expect(reader.projection?.visibility(of: tasks) == .more)
        #expect(reader.recommendationUpdatePlan.changes.isEmpty)

        #expect(await reader.undoProtectedChange() == .restored)
        #expect(patches.count == 2)
        let undoPatch = try #require(patches.last)
        #expect(undoPatch.revision == UIPlacementRevision("rev-2"))
        #expect(undoPatch.presetId == nil)
        #expect(undoPatch.operations == [.undoGroupedAdoption(
            UIPlacementUndoGroupedAdoption(revision: UIPlacementRevision("rev-2")))])
        #expect(reader.protectedUndo == nil)
        #expect(reader.projection?.visibility(of: tasks) == .hidden)
        #expect(!reader.recommendationUpdatePlan.changes.isEmpty)
    }

    @Test(arguments: [(409, ""), (400, "recommendation_conflict"), (400, "revision_conflict")])
    func recommendationConflictRereadsOnceWithoutReplaying(status: Int, code: String) async throws {
        let fixture = makeFixture()
        var reads = 0
        var patches: [UIPlacementPatch] = []
        let reader = makeReader(scope: .iPhone, regions: [fixture.region])
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            throw UIPlacementReader.HTTPFailure(status: status, code: code)
        }) {
            reads += 1
            var latest = fixture.layout
            latest.revision = UIPlacementRevision("rev-\(reads)")
            if reads > 1 {
                latest.overrides = [UIPlacementBucket(scope: clientScope, regionId: header, entries: [
                    UIPlacementEntry(id: tasks, visibility: .pinned),
                ])]
            }
            return try JSON.encoder.encode(State(layout: latest, recommendation: fixture.recommendation))
        }?.value

        let all = Set(reader.recommendationUpdatePlan.changes.map(\.id))
        #expect(await reader.applyRecommendationUpdate(selecting: all) == .conflict)
        #expect(reads == 2)
        #expect(patches.count == 1)
        #expect(reader.editor().feedback == .conflict)
        #expect(reader.recommendationUpdatePlan.revision == UIPlacementRevision("rev-2"))
        let refreshed = try #require(reader.recommendationUpdatePlan.changes.first { $0.entryId == tasks })
        #expect(refreshed.currentValue == .visibility(.pinned))
        #expect(refreshed.overwritesUserOverride)

        // Another explicit choice uses the refreshed revision; nothing was replayed automatically.
        let remaining = Set(reader.recommendationUpdatePlan.changes.map(\.id))
        _ = await reader.applyRecommendationUpdate(selecting: remaining)
        #expect(patches.count == 2)
        #expect(patches.last?.revision == UIPlacementRevision("rev-2"))
    }

    @Test func unavailableReadOnlyLegacyAndMatchingLayoutsNeverWrite() async throws {
        let fixture = makeFixture()
        let reject: UIPlacementReader.Write = { _ in
            Issue.record("Unexpected write")
            return Data()
        }

        // Older Hub without placements support.
        let legacy = makeReader(scope: .iPhone, regions: [fixture.region])
        await legacy.hello(UIPlacementHello(features: [], owner: nil), write: reject) {
            throw UIPlacementReader.HTTPFailure(status: 404)
        }?.value
        #expect(!legacy.recommendationUpdatePlan.available)
        #expect(legacy.planRecommendationUpdate() == legacy.recommendationUpdatePlan)
        #expect(await legacy.applyRecommendationUpdate(selecting: []) == .unavailable)

        // Advertised placements without a readable owner is read-only.
        let readOnlyHello = makeReader(scope: .iPhone, regions: [fixture.region])
        await readOnlyHello.hello(UIPlacementHello(features: [UIPlacementHello.feature], owner: nil),
                                 write: reject) { Data() }?.value
        #expect(await readOnlyHello.applyRecommendationUpdate(selecting: []) == .readOnly)

        // A ready snapshot without a writer cannot apply.
        let writerless = makeReader(scope: .iPhone, regions: [fixture.region])
        await writerless.hello(hello) {
            try JSON.encoder.encode(State(layout: fixture.layout, recommendation: fixture.recommendation))
        }?.value
        #expect(writerless.recommendationUpdatePlan.available)
        let all = Set(writerless.recommendationUpdatePlan.changes.map(\.id))
        #expect(await writerless.applyRecommendationUpdate(selecting: all) == .readOnly)

        // A matching layout is a no-op and an empty digest is unavailable.
        let matching = makeReader(scope: .iPhone, regions: [fixture.region])
        var matched = fixture.layout
        matched.baseline = [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header, entries: [
            hosted(tasks, .more), hosted(share, .pinned),
        ])]
        matched.overrides = []
        await matching.hello(hello, write: reject) {
            try JSON.encoder.encode(State(layout: matched, recommendation: fixture.recommendation))
        }?.value
        #expect(matching.recommendationUpdatePlan.available)
        #expect(matching.recommendationUpdatePlan.changes.isEmpty)
        #expect(await matching.applyRecommendationUpdate(selecting: []) == .noChange)

        let noDigest = makeReader(scope: .iPhone, regions: [fixture.region])
        var recommendation = fixture.recommendation
        recommendation.digest = ""
        await noDigest.hello(hello, write: reject) {
            try JSON.encoder.encode(State(layout: fixture.layout, recommendation: recommendation))
        }?.value
        #expect(!noDigest.recommendationUpdatePlan.available)
        #expect(await noDigest.applyRecommendationUpdate(selecting: []) == .unavailable)
    }

    // MARK: - Fixtures

    private var hello: UIPlacementHello {
        UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature], owner: owner)
    }

    private func hosted(_ id: UIPlacementID, _ visibility: UIPlacementVisibility,
                        hosts: [String] = ["web", "ios", "macos"]) -> UIPlacementEntry {
        UIPlacementEntry(id: id, binding: UIPlacementBinding(hosts: hosts), visibility: visibility)
    }

    private struct Fixture {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
        let region: UIPlacementRegion
    }

    private func makeFixture() -> Fixture {
        let layout = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header, entries: [
                hosted(tasks, .hidden), hosted(share, .pinned),
            ])])
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header, entries: [
                hosted(tasks, .more), hosted(share, .pinned),
            ])])
        return Fixture(layout: layout, recommendation: recommendation,
                       region: UIPlacementRegion(id: header, entries: [tasks, share]))
    }

    private func makeReader(scope: AppleUIPlacementScope, regions: [UIPlacementRegion]) -> UIPlacementReader {
        UIPlacementReader(scope: scope, region: regions[0], additionalRegions: Array(regions.dropFirst()))
    }

    private struct State: Encodable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
    }

    private func allPermutations(_ items: [UIPlacementID]) -> [[UIPlacementID]] {
        guard items.count > 1 else { return [items] }
        return items.enumerated().flatMap { index, head in
            var rest = items
            rest.remove(at: index)
            return allPermutations(rest).map { [head] + $0 }
        }
    }

    /// Exact JS/Swift simulation of server `adoptLeaf("order")` + `recommendedOrder` + `permute`.
    private func simulateServerOrderAdopt(_ baseline: [UIPlacementID], recOrder: [UIPlacementID],
                                          confirmed: [UIPlacementID]) -> [UIPlacementID] {
        func move(_ ids: [UIPlacementID], _ id: UIPlacementID, before anchor: UIPlacementID) -> [UIPlacementID] {
            var next = ids
            guard let from = next.firstIndex(of: id) else { return ids }
            next.remove(at: from)
            guard let to = next.firstIndex(of: anchor) else { return ids }
            next.insert(id, at: to)
            return next
        }
        func recommendedOrder(_ before: [UIPlacementID], _ id: UIPlacementID) -> [UIPlacementID] {
            guard let at = recOrder.firstIndex(of: id) else { return before }
            for anchor in recOrder[(at + 1)...] where before.contains(anchor) {
                return move(before, id, before: anchor)
            }
            for index in stride(from: at - 1, through: 0, by: -1) where before.contains(recOrder[index]) {
                var next = before
                guard let from = next.firstIndex(of: id) else { return before }
                next.remove(at: from)
                guard let to = next.firstIndex(of: recOrder[index]) else { return before }
                next.insert(id, at: to + 1)
                return next
            }
            return before
        }
        func permute(_ ids: [UIPlacementID], _ order: [UIPlacementID]) -> [UIPlacementID] {
            guard !order.isEmpty else { return ids }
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
        var base = baseline
        var exact: [UIPlacementID] = []
        for id in confirmed {
            base = recommendedOrder(base, id)
            exact.removeAll { $0 == id }
        }
        return permute(permute(base, []), exact)
    }
}
