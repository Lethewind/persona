import PersonaModuleAPI
import PersonaWire
import Testing

struct MessageProcessPlacementTests {
    private let source = UIPlacementID("core/message.turn-sources")
    private let blocks = MessageProcessBlock.allCases

    @Test(arguments: AppleUIPlacementScope.allCases)
    func catalogAndUnadoptedLayoutMatchTheNativeHost(scope: AppleUIPlacementScope) {
        let expected: [MessageProcessBlock] = scope == .mac
            ? [.backgroundActivity, .answer]
            : [.backgroundActivity, .thinking, .workSteps, .answer, .turnChanges]
        let registration = MessageProcessBlock.registration(on: scope)
        #expect(registration.entries == Set(expected.map(\.id)))
        #expect(!registration.entries.contains(source))
        #expect(MessageProcessLayout(project(.init(), on: scope), on: scope).order == expected)
    }

    @Test(arguments: AppleUIPlacementScope.allCases)
    func backgroundActivityFoldSwitchMapsHiddenAndPinnedAndLeavesAbsentNil(scope: AppleUIPlacementScope) {
        let hosts = ["web", "ios", "macos", "android", "harmony"]
        func projection(_ visibility: UIPlacementVisibility?) -> UIPlacementProjection {
            let entries = MessageProcessBlock.blocks(on: scope).compactMap { block -> UIPlacementEntry? in
                if block == .backgroundActivity {
                    guard let visibility else { return nil }
                    return UIPlacementEntry(id: block.id, binding: .init(hosts: hosts), visibility: visibility)
                }
                return UIPlacementEntry(id: block.id, binding: .init(hosts: hosts), visibility: .pinned)
            }
            let bucket = UIPlacementBucket(scope: .init("global"), regionId: MessageProcessBlock.regionID, entries: entries)
            return UIPlacementProjection(layout: .init(baseline: [bucket]), recommendation: .init(baseline: [bucket]),
                                         scope: scope, region: MessageProcessBlock.registration(on: scope))
        }

        // hidden is the default fold state; pinned expands every background round.
        let hidden = MessageProcessLayout(projection(.hidden), on: scope)
        #expect(hidden.foldsBackgroundActivity == true)
        #expect(MessageProcessLayout.foldsBackgroundActivity(projection(.hidden), on: scope) == true)
        #expect(!hidden.shows(.backgroundActivity))
        let pinned = MessageProcessLayout(projection(.pinned), on: scope)
        #expect(pinned.foldsBackgroundActivity == false)
        #expect(MessageProcessLayout.foldsBackgroundActivity(projection(.pinned), on: scope) == false)
        #expect(pinned.shows(.backgroundActivity))

        // An older hub that omits the leaf, a missing projection, or an unsupported visibility falls back.
        #expect(MessageProcessLayout(projection(nil), on: scope).foldsBackgroundActivity == nil)
        #expect(MessageProcessLayout(nil, on: scope).foldsBackgroundActivity == nil)
        #expect(MessageProcessLayout(projection(.more), on: scope).foldsBackgroundActivity == nil)
    }

    @Test func globalOrderAndHiddenBlocksRespectDeviceScopeAndProtection() {
        let global = bucket("global", order: [.answer, .turnChanges, .thinking, .workSteps], hidden: [.answer, .thinking])
        let phone = bucket("ios:compact", order: [.thinking, .answer, .workSteps, .turnChanges], hidden: [.workSteps])
        let layout = UIPlacementLayout(baseline: [baseline], overrides: [global, phone])
        let tablet = MessageProcessLayout(project(layout, on: .iPad), on: .iPad)
        #expect(tablet.order == [.backgroundActivity, .answer, .turnChanges, .thinking, .workSteps])
        #expect(tablet.shows(.answer) && !tablet.shows(.thinking) && tablet.shows(.workSteps))
        let compact = MessageProcessLayout(project(layout, on: .iPhone), on: .iPhone)
        #expect(compact.order == [.backgroundActivity, .thinking, .answer, .workSteps, .turnChanges])
        #expect(compact.shows(.answer) && !compact.shows(.thinking) && !compact.shows(.workSteps))
        let mac = project(layout, on: .mac)
        #expect(mac.entries.map(\.id) == [MessageProcessBlock.backgroundActivity.id, MessageProcessBlock.answer.id])
        #expect(mac.visibility(of: MessageProcessBlock.answer.id) == .pinned)
    }

    private var baseline: UIPlacementBucket {
        var entries = blocks.map { block in
            // The shared background fold switch and the protected answer body ship on every Apple host; the other
            // process blocks are iOS-only in the current catalog.
            let hosts: [String] = (block == .answer || block == .backgroundActivity)
                ? ["web", "ios", "macos", "android", "harmony"]
                : ["web", "ios"]
            return UIPlacementEntry(id: block.id, binding: .init(hosts: hosts), visibility: .pinned)
        }
        entries.insert(.init(id: source, binding: .init(hosts: ["web"]), visibility: .pinned), at: 3)
        return UIPlacementBucket(scope: .init("global"), regionId: MessageProcessBlock.regionID, entries: entries)
    }

    private func project(_ layout: UIPlacementLayout, on scope: AppleUIPlacementScope) -> UIPlacementProjection {
        UIPlacementProjection(layout: layout, recommendation: .init(baseline: [baseline]),
                              scope: scope, region: MessageProcessBlock.registration(on: scope))
    }

    private func bucket(_ scope: String, order: [MessageProcessBlock], hidden: [MessageProcessBlock]) -> UIPlacementBucket {
        UIPlacementBucket(scope: .init(scope), regionId: MessageProcessBlock.regionID,
                          entries: hidden.map { UIPlacementEntry(id: $0.id, visibility: .hidden) }, order: order.map(\.id))
    }
}
