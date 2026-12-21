import Foundation
import PersonaWire
import Testing

@MainActor struct UIPlacementPresetTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout"))
    private let global = UIPlacementScope("global")
    private let clientScope = UIPlacementScope("ios:compact")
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

    @Test func plansCompactFocusAcrossClientAndGlobalScopesWithOverrideFlags() throws {
        let overrides = [
            UIPlacementBucket(scope: clientScope, regionId: header, limit: 6),
            UIPlacementBucket(scope: global, regionId: header, entries: [UIPlacementEntry(id: files, visibility: .pinned)]),
            UIPlacementBucket(scope: clientScope, regionId: chrome, entries: [UIPlacementEntry(id: goalBar, visibility: .hidden)])
        ]
        let fixture = makeFixture(overrides: overrides)
        let plan = UIPlacementProjection.planPresetApply(layout: fixture.layout, recommendation: fixture.recommendation,
                                                          scope: .iPhone)
        #expect(plan.available)
        #expect(plan.presetId == .compactFocus)
        #expect(plan.scope == clientScope)
        #expect(plan.revision == UIPlacementRevision("rev-p1"))
        #expect(plan.globalChangeCount == 1)
        #expect(plan.overrideCount == 2)
        #expect(!plan.changes.contains { $0.entryId == goalBar })

        let backgroundChange = try #require(plan.changes.first { $0.entryId == background })
        #expect(backgroundChange.targetScope == global)
        #expect(backgroundChange.isGlobalProductSwitch)
        #expect(backgroundChange.currentVisibility == .pinned)
        #expect(backgroundChange.targetVisibility == .hidden)
        #expect(!backgroundChange.overwritesUserOverride)
        for change in plan.changes where change.entryId != background {
            #expect(change.targetScope == clientScope)
            #expect(!change.isGlobalProductSwitch)
        }

        let limit = try #require(plan.changes.first { $0.regionId == header && $0.leaf == .limit })
        #expect(limit.entryId == nil)
        #expect(limit.currentLimit == 6)
        #expect(limit.targetLimit == 2)
        #expect(limit.overwritesUserOverride)
        #expect(plan.changes.first { $0.entryId == files }?.overwritesUserOverride == true)
        #expect(plan.changes.first { $0.entryId == newChat }?.overwritesUserOverride == false)

        #expect(plan.operations.contains(.setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: global, regionId: process, id: background), visibility: .hidden))))
        #expect(plan.operations.contains(.setLimit(UIPlacementSetLimit(
            target: UIPlacementTarget(scope: clientScope, regionId: header), limit: 2))))
        #expect(plan.operations.contains(.setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: clientScope, regionId: header, id: files), visibility: .more))))
        #expect(!plan.operations.contains { op in
            if case .setVisibility(let value) = op {
                return value.target.id == background && value.target.scope != global
            }
            return false
        })
        #expect(!plan.operations.contains { op in
            if case .adoptRecommendation = op { return true }
            return false
        })
    }

    @Test func applyPresetSendsOneAtomicTaggedPatchAndExposesProtectedUndo() async throws {
        let overrides = [
            UIPlacementBucket(scope: clientScope, regionId: header, limit: 6),
            UIPlacementBucket(scope: global, regionId: header, entries: [UIPlacementEntry(id: files, visibility: .pinned)])
        ]
        let initial = makeFixture(overrides: overrides)
        let plan = UIPlacementProjection.planPresetApply(layout: initial.layout, recommendation: initial.recommendation,
                                                          scope: .iPhone)
        var applied = initial.layout
        applied.revision = UIPlacementRevision("rev-p2")
        applied.overrides = [
            UIPlacementBucket(scope: global, regionId: process,
                              entries: [UIPlacementEntry(id: background, visibility: .hidden)]),
            UIPlacementBucket(scope: clientScope, regionId: header,
                              entries: [UIPlacementEntry(id: files, visibility: .more),
                                        UIPlacementEntry(id: newChat, visibility: .more)], limit: 2)
        ]
        let undo = UIPlacementProtectedUndo(revision: UIPlacementRevision("rev-p2"),
                                            scopes: [clientScope, global], presetId: .compactFocus)
        var patches: [UIPlacementPatch] = []
        let reader = makeReader()
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            return try JSON.encoder.encode(UIPlacementReceipt(layout: applied, protectedUndo: undo))
        }) {
            try JSON.encoder.encode(State(layout: initial.layout, recommendation: initial.recommendation))
        }?.value

        #expect(reader.presets == [compactFocus])
        #expect(reader.protectedUndo == nil)
        let outcome = await reader.applyPreset()
        #expect(outcome == .applied)
        #expect(patches.count == 1)
        let patch = try #require(patches.first)
        #expect(patch.owner == owner)
        #expect(patch.revision == UIPlacementRevision("rev-p1"))
        #expect(patch.presetId == .compactFocus)
        #expect(patch.operations == plan.operations)
        let encoded = try JSON.encoder.encode(patch)
        let json = try #require(String(data: encoded, encoding: .utf8))
        #expect(json.contains(#""preset_id":"compact_focus""#))
        #expect(try JSON.decoder.decode(UIPlacementPatch.self, from: encoded) == patch)

        #expect(reader.protectedUndo == undo)
        #expect(reader.protectedUndo?.presetId == .compactFocus)
        #expect(reader.projection(in: process)?.visibility(of: background) == .hidden)
        #expect(reader.projection?.visibility(of: files) == .more)
        #expect(reader.projection?.visibility(of: newChat) == .more)
        #expect(reader.projection?.limit == 2)
    }

    @Test func alreadyMatchingPresetIsANoOpWithoutAPatch() async throws {
        let matched = makeFixture(overrides: [
            UIPlacementBucket(scope: global, regionId: process,
                              entries: [UIPlacementEntry(id: background, visibility: .hidden)]),
            UIPlacementBucket(scope: clientScope, regionId: header,
                              entries: [UIPlacementEntry(id: files, visibility: .more),
                                        UIPlacementEntry(id: newChat, visibility: .more)], limit: 2),
            UIPlacementBucket(scope: clientScope, regionId: chrome, entries: [
                UIPlacementEntry(id: relationBar, visibility: .hidden),
                UIPlacementEntry(id: topicsBar, visibility: .hidden),
                UIPlacementEntry(id: goalBar, visibility: .hidden)
            ]),
            UIPlacementBucket(scope: clientScope, regionId: sidebarConversations, entries: [
                UIPlacementEntry(id: statusCounts, visibility: .hidden),
                UIPlacementEntry(id: rowMachine, visibility: .hidden),
                UIPlacementEntry(id: origin, visibility: .hidden),
                UIPlacementEntry(id: secondaryHints, visibility: .hidden),
                UIPlacementEntry(id: hoverCard, visibility: .hidden)
            ], limit: 3),
            UIPlacementBucket(scope: clientScope, regionId: sidebarAgents, entries: [
                UIPlacementEntry(id: agentsCounts, visibility: .hidden),
                UIPlacementEntry(id: pinnedChip, visibility: .hidden)
            ])
        ], backgroundLayoutVisibility: .hidden)

        let plan = UIPlacementProjection.planPresetApply(layout: matched.layout,
                                                          recommendation: matched.recommendation, scope: .iPhone)
        #expect(plan.available)
        #expect(plan.changes.isEmpty)
        #expect(plan.operations.isEmpty)
        #expect(plan.globalChangeCount == 0)
        #expect(plan.overrideCount == 0)

        var writes = 0
        let reader = makeReader()
        await reader.hello(hello, write: { _ in
            writes += 1
            return Data()
        }) {
            try JSON.encoder.encode(State(layout: matched.layout, recommendation: matched.recommendation))
        }?.value
        #expect(await reader.applyPreset() == .noChange)
        #expect(writes == 0)
    }

    @Test func unadoptedEntryPrependsAdoptionAndUnhostedEntriesAreSkipped() throws {
        let fixture = makeFixture(omitFromLayout: [newChat], chromeHosts: ["web"])
        let plan = UIPlacementProjection.planPresetApply(layout: fixture.layout, recommendation: fixture.recommendation,
                                                          scope: .iPhone)
        #expect(plan.available)
        let adoption = try #require(plan.operations.first)
        #expect(adoption == .adoptRecommendation(UIPlacementAdoptRecommendation(
            revision: UIPlacementRevision("rev-p1"), recommendationDigest: "digest-p1",
            confirmed: [UIPlacementConfirmation(
                target: UIPlacementTarget(scope: clientScope, regionId: header, id: newChat), leaf: .binding)])))
        let newChatChange = try #require(plan.changes.first { $0.entryId == newChat })
        #expect(newChatChange.requiresBindingAdoption)
        #expect(plan.operations.contains(.setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: clientScope, regionId: header, id: newChat), visibility: .more))))
        #expect(!plan.changes.contains { $0.regionId == chrome })
        #expect(!plan.operations.contains { op in
            if case .setVisibility(let value) = op { return value.target.regionId == chrome }
            return false
        })
    }

    @Test(arguments: AppleUIPlacementScope.allCases)
    func globalProductSwitchClearsShadowingNarrowOverrideWhenGlobalIsHidden(scope: AppleUIPlacementScope) async throws {
        let narrow = UIPlacementScope(scope.rawValue)
        let fixture = makeFixture(overrides: [
            UIPlacementBucket(scope: narrow, regionId: process,
                              entries: [UIPlacementEntry(id: background, visibility: .pinned)])
        ], backgroundLayoutVisibility: .hidden)
        let plan = UIPlacementProjection.planPresetApply(layout: fixture.layout,
                                                          recommendation: fixture.recommendation, scope: scope)
        #expect(plan.available)
        #expect(!plan.operations.isEmpty)
        let change = try #require(plan.changes.first { $0.entryId == background })
        #expect(change.isGlobalProductSwitch)
        #expect(change.targetScope == global)
        #expect(change.currentVisibility == .pinned)
        #expect(change.targetVisibility == .hidden)
        #expect(change.overwritesUserOverride)
        #expect(!change.requiresBindingAdoption)
        #expect(plan.globalChangeCount == 1)
        #expect(plan.operations.contains(.setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: global, regionId: process, id: background), visibility: .hidden))))
        #expect(plan.operations.contains(.clearOverride(UIPlacementClearOverride(
            target: UIPlacementTarget(scope: narrow, regionId: process, id: background), leaf: .visibility))))

        let undo = UIPlacementProtectedUndo(revision: UIPlacementRevision("rev-p2"),
                                            scopes: [global, narrow], presetId: .compactFocus)
        var patches: [UIPlacementPatch] = []
        let reader = makeReader(scope: scope)
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            if patch.operations.first?.op == "undo_grouped_adoption" {
                var restored = fixture.layout
                restored.revision = UIPlacementRevision("rev-p3")
                return try JSON.encoder.encode(UIPlacementReceipt(layout: restored))
            }
            return try JSON.encoder.encode(applying(patch, to: fixture.layout, revision: "rev-p2",
                                                    protectedUndo: undo))
        }) {
            try JSON.encoder.encode(State(layout: fixture.layout, recommendation: fixture.recommendation))
        }?.value
        #expect(reader.projection(in: process)?.visibility(of: background) == .pinned)

        #expect(await reader.applyPreset() == .applied)
        #expect(patches.count == 1)
        let patch = try #require(patches.first)
        #expect(patch.presetId == .compactFocus)
        #expect(patch.revision == UIPlacementRevision("rev-p1"))
        #expect(patch.operations == plan.operations)
        #expect(reader.protectedUndo == undo)
        #expect(reader.projection(in: process)?.visibility(of: background) == .hidden)
        #expect(await reader.applyPreset() == .noChange)
        #expect(patches.count == 1)

        #expect(await reader.undoProtectedChange() == .restored)
        #expect(patches.count == 2)
        #expect(patches.last?.presetId == nil)
        #expect(patches.last?.operations == [.undoGroupedAdoption(
            UIPlacementUndoGroupedAdoption(revision: UIPlacementRevision("rev-p2")))])
        #expect(reader.protectedUndo == nil)
        #expect(reader.projection(in: process)?.visibility(of: background) == .pinned)
    }

    @Test func globalProductSwitchWritesGlobalAndClearsAllNarrowOverridesWhenPinned() async throws {
        let compact = UIPlacementScope("compact")
        let client = UIPlacementScope(AppleUIPlacementScope.iPhone.rawValue)
        let fixture = makeFixture(overrides: [
            UIPlacementBucket(scope: compact, regionId: process,
                              entries: [UIPlacementEntry(id: background, visibility: .pinned)]),
            UIPlacementBucket(scope: client, regionId: process,
                              entries: [UIPlacementEntry(id: background, visibility: .pinned)])
        ], backgroundLayoutVisibility: .pinned)
        let plan = UIPlacementProjection.planPresetApply(layout: fixture.layout,
                                                          recommendation: fixture.recommendation, scope: .iPhone)
        let change = try #require(plan.changes.first { $0.entryId == background })
        #expect(change.currentVisibility == .pinned)
        #expect(change.targetVisibility == .hidden)
        #expect(change.overwritesUserOverride)
        #expect(!change.requiresBindingAdoption)

        let globalSet = try #require(plan.operations.firstIndex(of: .setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: global, regionId: process, id: background), visibility: .hidden))))
        let compactClear = try #require(plan.operations.firstIndex(of: .clearOverride(UIPlacementClearOverride(
            target: UIPlacementTarget(scope: compact, regionId: process, id: background), leaf: .visibility))))
        let clientClear = try #require(plan.operations.firstIndex(of: .clearOverride(UIPlacementClearOverride(
            target: UIPlacementTarget(scope: client, regionId: process, id: background), leaf: .visibility))))
        #expect(globalSet < compactClear && compactClear < clientClear)
        #expect(!plan.operations.contains { op in
            if case .adoptRecommendation = op { return true }
            return false
        })

        let undo = UIPlacementProtectedUndo(revision: UIPlacementRevision("rev-p2"),
                                            scopes: [global, compact, client], presetId: .compactFocus)
        var patches: [UIPlacementPatch] = []
        let reader = makeReader(scope: .iPhone)
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            if patch.operations.first?.op == "undo_grouped_adoption" {
                var restored = fixture.layout
                restored.revision = UIPlacementRevision("rev-p3")
                return try JSON.encoder.encode(UIPlacementReceipt(layout: restored))
            }
            return try JSON.encoder.encode(applying(patch, to: fixture.layout, revision: "rev-p2",
                                                    protectedUndo: undo))
        }) {
            try JSON.encoder.encode(State(layout: fixture.layout, recommendation: fixture.recommendation))
        }?.value
        #expect(reader.projection(in: process)?.visibility(of: background) == .pinned)
        #expect(await reader.applyPreset() == .applied)
        #expect(patches.count == 1)
        #expect(patches.first?.presetId == .compactFocus)
        #expect(patches.first?.operations == plan.operations)
        #expect(reader.protectedUndo == undo)
        #expect(reader.projection(in: process)?.visibility(of: background) == .hidden)
        #expect(await reader.undoProtectedChange() == .restored)
        #expect(patches.count == 2)
        #expect(patches.last?.presetId == nil)
        #expect(reader.projection(in: process)?.visibility(of: background) == .pinned)
    }

    @Test func globalProductSwitchAlreadyHiddenWithNarrowHiddenOverrideIsANoOp() async throws {
        let client = UIPlacementScope(AppleUIPlacementScope.iPhone.rawValue)
        let matchedOverrides = compactFocus.overrides.map { bucket -> UIPlacementBucket in
            var copy = bucket
            copy.scope = bucket.regionId == process ? global : client
            return copy
        } + [
            UIPlacementBucket(scope: client, regionId: process,
                              entries: [UIPlacementEntry(id: background, visibility: .hidden)])
        ]
        let matched = makeFixture(overrides: matchedOverrides, backgroundLayoutVisibility: .hidden)
        let plan = UIPlacementProjection.planPresetApply(layout: matched.layout,
                                                          recommendation: matched.recommendation, scope: .iPhone)
        #expect(plan.available)
        #expect(plan.changes.isEmpty)
        #expect(plan.operations.isEmpty)

        var writes = 0
        let reader = makeReader(scope: .iPhone)
        await reader.hello(hello, write: { _ in
            writes += 1
            return Data()
        }) {
            try JSON.encoder.encode(State(layout: matched.layout, recommendation: matched.recommendation))
        }?.value
        #expect(await reader.applyPreset() == .noChange)
        #expect(writes == 0)
    }

    @Test func unadoptedGlobalProductSwitchAdoptsAtGlobalScope() throws {
        let fixture = makeFixture(omitFromLayout: [background], backgroundLayoutVisibility: .hidden)
        let plan = UIPlacementProjection.planPresetApply(layout: fixture.layout,
                                                          recommendation: fixture.recommendation, scope: .iPhone)
        let adoption = try #require(plan.operations.first)
        #expect(adoption == .adoptRecommendation(UIPlacementAdoptRecommendation(
            revision: UIPlacementRevision("rev-p1"), recommendationDigest: "digest-p1",
            confirmed: [UIPlacementConfirmation(
                target: UIPlacementTarget(scope: global, regionId: process, id: background), leaf: .binding)])))
        let change = try #require(plan.changes.first { $0.entryId == background })
        #expect(change.requiresBindingAdoption)
        #expect(change.currentVisibility == nil)
        #expect(change.targetVisibility == .hidden)
        #expect(plan.operations.contains(.setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: global, regionId: process, id: background), visibility: .hidden))))
    }

    @Test(arguments: ["compact", "ios:compact"])
    func globalProductSwitchRequiresAdoptionWhenBindingExistsOnlyInNarrowerScope(bindingScope: String) throws {
        let fixture = narrowerOnlyBackgroundFixture(bindingScope: UIPlacementScope(bindingScope))
        let plan = UIPlacementProjection.planPresetApply(layout: fixture.layout,
                                                          recommendation: fixture.recommendation, scope: .iPhone)
        #expect(plan.available)
        let adoption = try #require(plan.operations.first)
        #expect(adoption == .adoptRecommendation(UIPlacementAdoptRecommendation(
            revision: UIPlacementRevision("rev-p1"), recommendationDigest: "digest-p1",
            confirmed: [UIPlacementConfirmation(
                target: UIPlacementTarget(scope: global, regionId: process, id: background), leaf: .binding)])))
        let change = try #require(plan.changes.first { $0.entryId == background })
        #expect(change.requiresBindingAdoption)
        #expect(change.currentVisibility == .pinned)
        #expect(change.targetVisibility == .hidden)
        #expect(change.overwritesUserOverride)
        let setVisibility = UIPlacementOp.setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: global, regionId: process, id: background), visibility: .hidden))
        let clearOverride = UIPlacementOp.clearOverride(UIPlacementClearOverride(
            target: UIPlacementTarget(scope: clientScope, regionId: process, id: background), leaf: .visibility))
        let setIndex = try #require(plan.operations.firstIndex(of: setVisibility))
        let clearIndex = try #require(plan.operations.firstIndex(of: clearOverride))
        #expect(plan.operations.firstIndex(of: adoption) == 0)
        #expect(0 < setIndex && setIndex < clearIndex)
    }

    @Test func globalProductSwitchRequiresAdoptionWhenGlobalBindingIsIncompatibleWithTargetScope() throws {
        let fixture = narrowerOnlyBackgroundFixture(bindingScope: clientScope, globalBindingHosts: ["web"])
        let plan = UIPlacementProjection.planPresetApply(layout: fixture.layout,
                                                          recommendation: fixture.recommendation, scope: .iPhone)
        #expect(plan.available)
        let adoption = try #require(plan.operations.first)
        #expect(adoption == .adoptRecommendation(UIPlacementAdoptRecommendation(
            revision: UIPlacementRevision("rev-p1"), recommendationDigest: "digest-p1",
            confirmed: [UIPlacementConfirmation(
                target: UIPlacementTarget(scope: global, regionId: process, id: background), leaf: .binding)])))
        let change = try #require(plan.changes.first { $0.entryId == background })
        #expect(change.requiresBindingAdoption)
        #expect(change.currentVisibility == .pinned)
        #expect(change.targetVisibility == .hidden)
        #expect(plan.operations.contains(.setVisibility(UIPlacementSetVisibility(
            target: UIPlacementTarget(scope: global, regionId: process, id: background), visibility: .hidden))))
        #expect(plan.operations.contains(.clearOverride(UIPlacementClearOverride(
            target: UIPlacementTarget(scope: clientScope, regionId: process, id: background), leaf: .visibility))))
    }

    @Test func entryChoicesFilterPresetVisibilityLeaves() throws {
        var fixture = makeFixture()
        let choices = UIPlacementEntryChoices(scope: clientScope, regionId: header, id: newChat,
                                              visibilities: [.pinned])
        fixture.recommendation.entryChoices = [choices]
        let plan = UIPlacementProjection.planPresetApply(layout: fixture.layout,
                                                          recommendation: fixture.recommendation, scope: .iPhone)
        #expect(plan.available)
        #expect(!plan.changes.contains { $0.entryId == newChat })
        #expect(!plan.operations.contains { op in
            if case .setVisibility(let value) = op { return value.target.id == newChat }
            return false
        })
        #expect(plan.changes.contains { $0.entryId == files })
    }

    @Test func decodesPresetsAndProtectedUndoAndClearsStaleMarkers() async throws {
        let withUndo = Data(#"""
        {"layout":{"owner":{"kind":"hub_public","hub_scope":"example-hub","manager_id":"layout"},
                   "revision":"rev-2","baseline":[],"overrides":[]},
         "recommendation":{"digest":"digest-p1","baseline":[{"scope":"global","region_id":"core/conversation.header","entries":[]}],
                           "presets":[{"id":"compact_focus","overrides":[{"scope":"global","region_id":"core/conversation.header","limit":2}]}]},
         "protected_undo":{"revision":"rev-2","scopes":["ios:compact"],"preset_id":"compact_focus"}}
        """#.utf8)
        let reader = makeReader()
        let reject: UIPlacementReader.Write = { _ in
            Issue.record("Unexpected write")
            return Data()
        }
        await reader.hello(hello, write: reject) { withUndo }?.value
        #expect(reader.presets.map(\.id) == [.compactFocus])
        #expect(reader.presets.first?.overrides.first?.limit == 2)
        #expect(reader.protectedUndo == UIPlacementProtectedUndo(
            revision: UIPlacementRevision("rev-2"), scopes: [clientScope], presetId: .compactFocus))
        #expect(reader.protectedUndo?.presetId == .compactFocus)

        // A marker bound to another revision is stale and never exposed.
        let stale = Data(#"""
        {"layout":{"owner":{"kind":"hub_public","hub_scope":"example-hub","manager_id":"layout"},
                   "revision":"rev-3","baseline":[],"overrides":[]},
         "recommendation":{"digest":"digest-p1","baseline":[]},
         "protected_undo":{"revision":"rev-2","scopes":["ios:compact"],"preset_id":"compact_focus"}}
        """#.utf8)
        await reader.hello(hello, write: reject) { stale }?.value
        #expect(reader.presets.isEmpty)
        #expect(reader.protectedUndo == nil)
        #expect(await reader.undoProtectedChange() == .unavailable)

        // Refresh replaces and then clears the previous undo; an older Hub omits both members cleanly.
        let updated = try JSON.encoder.encode(State(
            layout: UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-4")),
            recommendation: UIPlacementRecommendation(digest: "digest-p1"),
            protectedUndo: UIPlacementProtectedUndo(revision: UIPlacementRevision("rev-4"), scopes: [global])))
        await reader.hello(hello, write: reject) { updated }?.value
        #expect(reader.protectedUndo?.revision == UIPlacementRevision("rev-4"))
        #expect(reader.protectedUndo?.presetId == nil)
        let cleared = try JSON.encoder.encode(State(
            layout: UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-5")),
            recommendation: UIPlacementRecommendation(digest: "digest-p1")))
        await reader.hello(hello, write: reject) { cleared }?.value
        #expect(reader.protectedUndo == nil)
    }

    @Test(arguments: [(409, ""), (400, "revision_conflict"), (400, "recommendation_conflict")])
    func presetConflictRefreshesAndNeverReplays(status: Int, code: String) async throws {
        let initial = makeFixture()
        let latest = makeFixture(overrides: [
            UIPlacementBucket(scope: global, regionId: header, entries: [UIPlacementEntry(id: files, visibility: .hidden)])
        ], revision: "rev-p2")
        var reads = 0
        var writes = 0
        let reader = makeReader()
        await reader.hello(hello, write: { _ in
            writes += 1
            throw UIPlacementReader.HTTPFailure(status: status, code: code)
        }) {
            reads += 1
            let state = reads == 1
                ? State(layout: initial.layout, recommendation: initial.recommendation)
                : State(layout: latest.layout, recommendation: latest.recommendation)
            return try JSON.encoder.encode(state)
        }?.value

        #expect(reads == 1)
        #expect(await reader.applyPreset() == .conflict)
        #expect(writes == 1)
        #expect(reads == 2)
        #expect(reader.protectedUndo == nil)
        #expect(reader.projection?.visibility(of: files) == .hidden)
        #expect(reader.editor(for: files).feedback == .conflict)
        #expect(reader.editor(for: files).status == .ready)
        #expect(reader.planPresetApply().revision == UIPlacementRevision("rev-p2"))
        #expect(writes == 1)
    }

    @Test func protectedUndoSendsOneUntaggedUndoAndRestoresThePreImage() async throws {
        let before = makeFixture()
        var after = before.layout
        after.revision = UIPlacementRevision("rev-p2")
        after.overrides = [
            UIPlacementBucket(scope: global, regionId: process,
                              entries: [UIPlacementEntry(id: background, visibility: .hidden)]),
            UIPlacementBucket(scope: clientScope, regionId: header,
                              entries: [UIPlacementEntry(id: files, visibility: .more)], limit: 2)
        ]
        let undo = UIPlacementProtectedUndo(revision: UIPlacementRevision("rev-p2"),
                                            scopes: [clientScope, global], presetId: .compactFocus)
        var restored = before.layout
        restored.revision = UIPlacementRevision("rev-p3")
        var patches: [UIPlacementPatch] = []
        let reader = makeReader()
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            return try JSON.encoder.encode(UIPlacementReceipt(layout: restored))
        }) {
            try JSON.encoder.encode(State(layout: after, recommendation: before.recommendation, protectedUndo: undo))
        }?.value
        #expect(reader.protectedUndo == undo)
        #expect(reader.projection(in: process)?.visibility(of: background) == .hidden)
        #expect(reader.projection?.visibility(of: files) == .more)

        #expect(await reader.undoProtectedChange() == .restored)
        #expect(patches.count == 1)
        let patch = try #require(patches.first)
        #expect(patch.revision == UIPlacementRevision("rev-p2"))
        #expect(patch.operations == [.undoGroupedAdoption(
            UIPlacementUndoGroupedAdoption(revision: UIPlacementRevision("rev-p2")))])
        #expect(patch.presetId == nil)
        let json = try #require(String(data: JSON.encoder.encode(patch), encoding: .utf8))
        #expect(!json.contains("preset_id"))
        #expect(reader.protectedUndo == nil)
        #expect(reader.projection(in: process)?.visibility(of: background) == .pinned)
        #expect(reader.projection?.visibility(of: files) == .pinned)

        #expect(await reader.undoProtectedChange() == .unavailable)
        #expect(patches.count == 1)
    }

    @Test func protectedUndoConflictRefreshesAndNeverReplays() async throws {
        let before = makeFixture()
        var after = before.layout
        after.revision = UIPlacementRevision("rev-p2")
        after.overrides = [
            UIPlacementBucket(scope: global, regionId: header,
                              entries: [UIPlacementEntry(id: files, visibility: .more)])
        ]
        let undo = UIPlacementProtectedUndo(revision: UIPlacementRevision("rev-p2"),
                                            scopes: [clientScope, global], presetId: .compactFocus)
        var latest = before.layout
        latest.revision = UIPlacementRevision("rev-p3")
        latest.overrides = [
            UIPlacementBucket(scope: global, regionId: header,
                              entries: [UIPlacementEntry(id: files, visibility: .hidden)])
        ]
        var reads = 0
        var patches: [UIPlacementPatch] = []
        let reader = makeReader()
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            throw UIPlacementReader.HTTPFailure(status: 409)
        }) {
            reads += 1
            let state = reads == 1
                ? State(layout: after, recommendation: before.recommendation, protectedUndo: undo)
                : State(layout: latest, recommendation: before.recommendation)
            return try JSON.encoder.encode(state)
        }?.value

        #expect(reader.protectedUndo == undo)
        #expect(await reader.undoProtectedChange() == .conflict)
        #expect(patches.count == 1)
        #expect(patches.first?.operations == [.undoGroupedAdoption(
            UIPlacementUndoGroupedAdoption(revision: UIPlacementRevision("rev-p2")))])
        #expect(patches.first?.presetId == nil)
        #expect(reads == 2)
        #expect(reader.protectedUndo == nil)
        #expect(reader.projection?.visibility(of: files) == .hidden)
        #expect(reader.editor(for: files).feedback == .conflict)
        #expect(await reader.undoProtectedChange() == .unavailable)
        #expect(patches.count == 1)
    }

    @Test func ordinaryEditReceiptClearsConsumedProtectedUndo() async throws {
        let fixture = makeFixture()
        var withUndo = fixture.layout
        withUndo.revision = UIPlacementRevision("rev-p2")
        let undo = UIPlacementProtectedUndo(revision: UIPlacementRevision("rev-p2"), scopes: [global],
                                            presetId: .compactFocus)
        var saved = withUndo
        saved.revision = UIPlacementRevision("rev-p3")
        saved.overrides = [
            UIPlacementBucket(scope: global, regionId: header,
                              entries: [UIPlacementEntry(id: files, visibility: .hidden)])
        ]
        var patches: [UIPlacementPatch] = []
        let reader = makeReader()
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            return try JSON.encoder.encode(UIPlacementReceipt(layout: saved))
        }) {
            try JSON.encoder.encode(State(layout: withUndo, recommendation: fixture.recommendation, protectedUndo: undo))
        }?.value
        #expect(reader.protectedUndo != nil)

        await reader.edit(.setVisibility(.hidden), entry: files)
        #expect(patches.count == 1)
        #expect(patches.first?.presetId == nil)
        #expect(reader.protectedUndo == nil)
    }

    @Test func unavailableReadOnlyLegacyAndInvalidPresetNeverWrite() async throws {
        let fixture = makeFixture()
        let reject: UIPlacementReader.Write = { _ in
            Issue.record("Unexpected write")
            return Data()
        }

        // Older Hub omits the preset catalog.
        let oldHub = self.makeFixture(withPresets: false)
        let oldReader = makeReader()
        await oldReader.hello(hello, write: reject) {
            try JSON.encoder.encode(State(layout: oldHub.layout, recommendation: oldHub.recommendation))
        }?.value
        #expect(oldReader.presets.isEmpty)
        #expect(!oldReader.planPresetApply().available)
        #expect(oldReader.planPresetApply().operations.isEmpty)
        #expect(await oldReader.applyPreset() == .unavailable)

        // Unknown or empty preset IDs are unavailable.
        let reader = makeReader()
        await reader.hello(hello, write: reject) {
            try JSON.encoder.encode(State(layout: fixture.layout, recommendation: fixture.recommendation))
        }?.value
        let unknown = UIPlacementPresetID("unknown_preset")
        #expect(!reader.planPresetApply(unknown).available)
        #expect(reader.planPresetApply(unknown).operations.isEmpty)
        #expect(await reader.applyPreset(unknown) == .unavailable)
        #expect(!reader.planPresetApply(UIPlacementPresetID("")).available)
        #expect(await reader.undoProtectedChange() == .unavailable)

        // A ready snapshot without a writer is read-only.
        let readOnlyWriter = makeReader()
        await readOnlyWriter.hello(hello) {
            try JSON.encoder.encode(State(layout: fixture.layout, recommendation: fixture.recommendation))
        }?.value
        #expect(await readOnlyWriter.applyPreset() == .readOnly)

        // A Hub that does not advertise placements is legacy.
        let legacy = makeReader()
        let legacyHello = UIPlacementHello(features: [], owner: nil)
        await legacy.hello(legacyHello, write: reject) { throw UIPlacementReader.HTTPFailure(status: 404) }?.value
        #expect(!legacy.planPresetApply().available)
        #expect(await legacy.applyPreset() == .unavailable)
        #expect(await legacy.undoProtectedChange() == .unavailable)

        // A Hub that advertises placements without a read owner is read-only.
        let readOnly = makeReader()
        let readOnlyHello = UIPlacementHello(features: [UIPlacementHello.feature], owner: nil)
        await readOnly.hello(readOnlyHello, write: reject) { Data() }?.value
        #expect(await readOnly.applyPreset() == .readOnly)
        #expect(await readOnly.undoProtectedChange() == .readOnly)
    }

    // MARK: - Fixtures

    private var hello: UIPlacementHello {
        UIPlacementHello(features: [UIPlacementHello.feature], owner: owner)
    }

    private func makeReader(scope: AppleUIPlacementScope = .iPhone) -> UIPlacementReader {
        let headerRegion = UIPlacementRegion(id: header, entries: [files, newChat])
        let processRegion = UIPlacementRegion(id: process, entries: [background])
        return UIPlacementReader(scope: scope, region: headerRegion, additionalRegions: [processRegion])
    }

    private func narrowerOnlyBackgroundFixture(bindingScope: UIPlacementScope,
                                               globalBindingHosts: [String]? = nil) -> Fixture {
        var fixture = makeFixture(overrides: [
            UIPlacementBucket(scope: clientScope, regionId: process,
                              entries: [UIPlacementEntry(id: background, visibility: .pinned)])
        ], backgroundLayoutVisibility: .hidden)
        fixture.layout.baseline = fixture.layout.baseline.map { bucket in
            var copy = bucket
            if copy.scope == global && copy.regionId == process {
                if let globalBindingHosts {
                    copy.entries = copy.entries?.map { entry in
                        guard entry.id == background else { return entry }
                        var entry = entry
                        entry.binding = UIPlacementBinding(hosts: globalBindingHosts)
                        return entry
                    }
                } else {
                    copy.entries = copy.entries?.filter { $0.id != background }
                }
            }
            return copy
        }
        fixture.layout.baseline.append(UIPlacementBucket(
            scope: bindingScope, regionId: process,
            entries: [UIPlacementEntry(id: background, binding: UIPlacementBinding(hosts: ["ios"]),
                                       visibility: .pinned)]))
        return fixture
    }

    private func applying(_ patch: UIPlacementPatch, to layout: UIPlacementLayout, revision: String,
                          protectedUndo: UIPlacementProtectedUndo? = nil) -> UIPlacementReceipt {
        var result = layout
        result.revision = UIPlacementRevision(revision)
        for op in patch.operations {
            switch op {
            case .setVisibility(let change):
                guard let id = change.target.id else { continue }
                upsert(&result.overrides, scope: change.target.scope, regionId: change.target.regionId) { bucket in
                    var entries = bucket.entries ?? []
                    if let index = entries.firstIndex(where: { $0.id == id }) {
                        entries[index].visibility = change.visibility
                    } else {
                        entries.append(UIPlacementEntry(id: id, visibility: change.visibility))
                    }
                    bucket.entries = entries
                }
            case .setLimit(let change):
                upsert(&result.overrides, scope: change.target.scope, regionId: change.target.regionId) { bucket in
                    bucket.limit = change.limit
                }
            case .clearOverride(let change):
                guard let id = change.target.id, change.leaf == .visibility else { continue }
                if let index = result.overrides.firstIndex(where: {
                    $0.scope == change.target.scope && $0.regionId == change.target.regionId
                }) {
                    var bucket = result.overrides[index]
                    var entries = bucket.entries ?? []
                    if let entryIndex = entries.firstIndex(where: { $0.id == id }) {
                        entries[entryIndex].visibility = nil
                    }
                    bucket.entries = entries
                    result.overrides[index] = bucket
                }
            default:
                Issue.record("Unexpected preset operation \(op.op)")
            }
        }
        return UIPlacementReceipt(layout: result, protectedUndo: protectedUndo)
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

    private struct Fixture {
        var layout: UIPlacementLayout
        var recommendation: UIPlacementRecommendation
    }

    private struct State: Encodable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
        var protectedUndo: UIPlacementProtectedUndo? = nil

        enum CodingKeys: String, CodingKey {
            case layout
            case recommendation
            case protectedUndo = "protected_undo"
        }
    }

    private func hosted(_ id: UIPlacementID, _ visibility: UIPlacementVisibility,
                        hosts: [String] = ["web", "ios", "macos"]) -> UIPlacementEntry {
        UIPlacementEntry(id: id, binding: UIPlacementBinding(hosts: hosts), visibility: visibility)
    }

    private func recommendationBaseline(chromeHosts: [String] = ["web", "ios", "macos"],
                                        backgroundVisibility: UIPlacementVisibility) -> [UIPlacementBucket] {
        [
            UIPlacementBucket(scope: global, regionId: header, entries: [
                hosted(files, .pinned),
                hosted(newChat, .pinned)
            ], limit: 4),
            UIPlacementBucket(scope: global, regionId: chrome, entries: [
                hosted(relationBar, .pinned, hosts: chromeHosts),
                hosted(topicsBar, .pinned, hosts: chromeHosts),
                hosted(goalBar, .pinned, hosts: chromeHosts)
            ]),
            UIPlacementBucket(scope: global, regionId: process, entries: [
                hosted(background, backgroundVisibility)
            ]),
            UIPlacementBucket(scope: global, regionId: sidebarConversations, entries: [
                hosted(statusCounts, .pinned),
                hosted(rowMachine, .pinned),
                hosted(origin, .pinned),
                hosted(secondaryHints, .pinned),
                hosted(hoverCard, .pinned)
            ], limit: 5),
            UIPlacementBucket(scope: global, regionId: sidebarAgents, entries: [
                hosted(agentsCounts, .pinned),
                hosted(pinnedChip, .pinned)
            ])
        ]
    }

    private func makeFixture(overrides: [UIPlacementBucket] = [],
                             omitFromLayout: Set<UIPlacementID> = [],
                             withPresets: Bool = true,
                             chromeHosts: [String] = ["web", "ios", "macos"],
                             backgroundLayoutVisibility: UIPlacementVisibility = .pinned,
                             revision: String = "rev-p1") -> Fixture {
        let recommended = recommendationBaseline(chromeHosts: chromeHosts, backgroundVisibility: .hidden)
        var layoutBaseline = recommendationBaseline(chromeHosts: chromeHosts,
                                                    backgroundVisibility: backgroundLayoutVisibility)
        if !omitFromLayout.isEmpty {
            layoutBaseline = layoutBaseline.map { bucket in
                var copy = bucket
                copy.entries = copy.entries?.filter { !omitFromLayout.contains($0.id) }
                return copy
            }
        }
        return Fixture(
            layout: UIPlacementLayout(owner: owner, revision: UIPlacementRevision(revision),
                                      baseline: layoutBaseline, overrides: overrides),
            recommendation: UIPlacementRecommendation(digest: "digest-p1", baseline: recommended,
                                                       presets: withPresets ? [compactFocus] : nil))
    }
}
