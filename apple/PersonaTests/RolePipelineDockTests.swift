import Foundation
import PersonaWire
import SwiftUI
import Testing
import UIKit
@testable import Persona

@MainActor
struct RolePipelineDockTests {
    private static func makeSummary(
        state: RolePipelineState = .running,
        current: Int = 1,
        reworkRounds: Int = 0,
        maxReworkRounds: Int = 3,
        stages: [RolePipelineSummaryStage]? = nil,
        lastFinding: String? = nil,
        updatedAt: String = "2026-12-21T10:00:00Z"
    ) -> RolePipelineSummary {
        let defaultStages: [RolePipelineSummaryStage] = [
            .init(id: .init("s1"), kind: .investigate, role: .init("scout"), done: current > 0, current: current == 0),
            .init(id: .init("s2"), kind: .implement, role: .init("coder"), done: current > 1, current: current == 1, sentBack: state == .rework),
            .init(
                id: .init("s3"),
                kind: .verify,
                role: .init("verifier"),
                done: current > 2,
                current: current == 2,
                verifySeats: [
                    .init(role: .init("sec"), state: .passed),
                    .init(role: .init("perf"), state: .running),
                ]
            ),
        ]
        return RolePipelineSummary(
            state: state,
            current: current,
            total: (stages ?? defaultStages).count,
            reworkRounds: reworkRounds,
            maxReworkRounds: maxReworkRounds,
            stages: stages ?? defaultStages,
            lastFinding: lastFinding,
            updatedAt: updatedAt
        )
    }

    @Test func todoItemDecodesRolePipelineAndDirectionFieldsLeniently() throws {
        let legacy = Data(#"{"id":"t-legacy","title":"Legacy task"}"#.utf8)
        let decodedLegacy = try JSON.decoder.decode(TodoItem.self, from: legacy)
        #expect(decodedLegacy.rolePipeline == nil)
        #expect(decodedLegacy.directionID == nil)
        #expect(decodedLegacy.effectiveDirectionID == nil)

        let payload = Data(#"""
        {
          "id": "t-pipe",
          "title": "Fix login crash",
          "direction_id": "dir-1",
          "effective_direction_id": "dir-eff",
          "role_pipeline": {
            "state": "rework",
            "current": 1,
            "total": 3,
            "rework_rounds": 1,
            "max_rework_rounds": 3,
            "stages": [
              {"id": "s1", "kind": "investigate", "role": "scout", "done": true},
              {"id": "s2", "kind": "implement", "role": "coder", "current": true, "sent_back": true},
              {"id": "s3", "kind": "review", "role": "reviewer"}
            ],
            "updated_at": "2026-12-21T10:05:00Z"
          }
        }
        """#.utf8)
        let decoded = try JSON.decoder.decode(TodoItem.self, from: payload)
        #expect(decoded.rolePipeline?.state == .rework)
        #expect(decoded.rolePipeline?.current == 1)
        #expect(decoded.rolePipeline?.stages.count == 3)
        #expect(decoded.directionID == "dir-1")
        #expect(decoded.effectiveDirectionID == "dir-eff")

        let malformed = Data(#"{"id":"t-bad","title":"Bad pipe","role_pipeline":{"unexpected":true}}"#.utf8)
        let decodedBad = try JSON.decoder.decode(TodoItem.self, from: malformed)
        #expect(decodedBad.id == "t-bad")
        #expect(decodedBad.rolePipeline == nil)
    }

    @Test func scopingMatchesMainDirectionAndOrdinaryAssistant() {
        let mainTodo = TodoItem(id: "t1", title: "Main", origin: "main-1", manager: "mgr-a", rolePipeline: Self.makeSummary())
        let effTodo = TodoItem(id: "t2", title: "Eff", origin: "other", manager: "mgr-a", rolePipeline: Self.makeSummary(), effectiveDirectionID: "chat-dir")
        let dirTodo = TodoItem(id: "t3", title: "Dir", origin: "other", manager: "mgr-a", rolePipeline: Self.makeSummary(), directionID: "chat-dir")
        let supTodo = TodoItem(id: "t4", title: "Sup", origin: "other", supervision: TaskSupervision(supervisor: "chat-dir"), manager: "mgr-a", rolePipeline: Self.makeSummary())
        let originTodo = TodoItem(id: "t5", title: "Orig", origin: "chat-ord", manager: "mgr-a", rolePipeline: Self.makeSummary())
        let otherMgr = TodoItem(id: "t6", title: "OtherMgr", origin: "main-1", manager: "mgr-b", rolePipeline: Self.makeSummary())
        let normalTodo = TodoItem(id: "t7", title: "Normal", origin: "main-1", manager: "mgr-a")
        let completedTodo = TodoItem(id: "t8", title: "Done", origin: "main-1", manager: "mgr-a", rolePipeline: Self.makeSummary(state: .completed))

        let all = [mainTodo, effTodo, dirTodo, supTodo, originTodo, otherMgr, normalTodo, completedTodo]

        let mainVisible = RolePipelineDockLogic.visiblePipelines(todos: all, conversation: "main-1", isMain: true, manager: "mgr-a")
        #expect(Set(mainVisible.map(\.id)) == Set(["t1", "t2", "t3", "t4", "t5"]))
        #expect(RolePipelineDockLogic.activeCount(todos: all, conversation: "main-1", isMain: true, manager: "mgr-a") == 5)

        let dirVisible = RolePipelineDockLogic.visiblePipelines(todos: all, conversation: "chat-dir", isMain: false, manager: "mgr-a")
        #expect(Set(dirVisible.map(\.id)) == Set(["t2", "t3", "t4"]))

        let ordVisible = RolePipelineDockLogic.visiblePipelines(todos: all, conversation: "chat-ord", isMain: false, manager: "mgr-a")
        #expect(ordVisible.map(\.id) == ["t5"])

        let lingerVisible = RolePipelineDockLogic.visiblePipelines(todos: all, conversation: "main-1", isMain: true, manager: "mgr-a", lingerIDs: ["t8"])
        #expect(lingerVisible.contains { $0.id == "t8" })
    }

    @Test func urgencySortingAndStoppedOverrideMatchContract() {
        let ready = TodoItem(id: "ready", title: "Queued", manager: "m", rolePipeline: Self.makeSummary(state: .ready, current: 0, updatedAt: "2026-12-21T10:04:00Z"))
        let running = TodoItem(id: "run", title: "Running", manager: "m", rolePipeline: Self.makeSummary(state: .running, current: 1, updatedAt: "2026-12-21T10:03:00Z"))
        let rework = TodoItem(id: "rework", title: "Rework", manager: "m", rolePipeline: Self.makeSummary(state: .rework, current: 1, reworkRounds: 1, updatedAt: "2026-12-21T10:02:00Z"))
        let pendingReview = TodoItem(id: "review", title: "Review", manager: "m", rolePipeline: Self.makeSummary(state: .pendingReview, current: 2, updatedAt: "2026-12-21T10:05:00Z"))
        let stopped = TodoItem(id: "stopped", title: "Stopped", manager: "m", rolePipeline: Self.makeSummary(state: .running, current: 1, updatedAt: "2026-12-21T10:01:00Z"))

        let sorted = RolePipelineDockLogic.visiblePipelines(
            todos: [ready, running, rework, pendingReview, stopped],
            conversation: "main",
            isMain: true,
            manager: "m",
            statusOf: { $0.id == "stopped" ? .interrupted : .working }
        )
        #expect(sorted.map(\.id) == ["stopped", "rework", "run", "ready", "review"])
        #expect(sorted[0].stopped == .interrupted)
        #expect(RolePipelineDockLogic.capsuleLabel(items: [sorted[2]]).contains("@") == false)
    }

    @Test func hotSwapEligibilityAndRoleLabelMatchServerRules() {
        let singleStage: [RolePipelineSummaryStage] = [
            .init(id: .init("s1"), kind: .implement, role: .init("@coder"), current: true),
        ]
        let parallelStage: [RolePipelineSummaryStage] = [
            .init(
                id: .init("s1"),
                kind: .verify,
                role: .init("@verifier"),
                current: true,
                verifySeats: [.init(role: .init("@sec"), state: .running)]
            ),
        ]
        #expect(RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .running, current: 0, stages: singleStage)))
        #expect(RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .rework, current: 0, stages: singleStage)))
        #expect(RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .ready, current: 0, stages: singleStage)))
        #expect(!RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .needsUser, current: 0, stages: singleStage)))
        #expect(!RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .pendingReview, current: 0, stages: singleStage)))
        #expect(!RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .completed, current: 0, stages: singleStage)))
        #expect(!RolePipelineDockLogic.canHotSwap(Self.makeSummary(state: .running, current: 0, stages: parallelStage)))

        #expect(RolePipelineDockLogic.roleLabel("review") == "@review")
        #expect(RolePipelineDockLogic.roleLabel("@review") == "@review")
        #expect(RolePipelineDockLogic.stoppedState(pipelineState: .running, taskStatus: .usageLimit) == .usageLimit)
        #expect(RolePipelineDockLogic.stoppedState(pipelineState: .ready, taskStatus: .failed) == .failed)
        #expect(RolePipelineDockLogic.stoppedState(pipelineState: .pendingReview, taskStatus: .interrupted) == nil)
    }

    @Test func renderDemoScreenshotsWhenRequested() throws {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_DEMO_SHOTS_DIR"], !dir.isEmpty else { return }
        let outDir = URL(fileURLWithPath: dir, isDirectory: true)
        try FileManager.default.createDirectory(at: outDir, withIntermediateDirectories: true)

        let singleTodo = TodoItem(
            id: "p1",
            title: "修复弱网登录闪退",
            origin: "main",
            rolePipeline: Self.makeSummary(
                state: .running,
                current: 2,
                stages: [
                    .init(id: .init("s1"), kind: .investigate, role: .init("scout"), done: true),
                    .init(id: .init("s2"), kind: .implement, role: .init("coder"), done: true),
                    .init(
                        id: .init("s3"),
                        kind: .verify,
                        role: .init("verifier"),
                        current: true,
                        verifySeats: [
                            .init(role: .init("sec"), state: .passed),
                            .init(role: .init("perf"), state: .running),
                        ]
                    ),
                ]
            )
        )
        let reworkTodo = TodoItem(
            id: "p2",
            title: "优化同步队列背压",
            origin: "main",
            rolePipeline: Self.makeSummary(
                state: .rework,
                current: 1,
                reworkRounds: 1,
                maxReworkRounds: 3,
                lastFinding: "重试超时退避在断网恢复时缺少随机抖动。"
            )
        )
        let singleItem = RolePipelineDockItem(todo: singleTodo, summary: singleTodo.rolePipeline!, stopped: nil)
        let reworkItem = RolePipelineDockItem(todo: reworkTodo, summary: reworkTodo.rolePipeline!, stopped: nil)

        try savePNG(
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                RolePipelineLaunchReceipt(summary: singleItem.summary)
                HStack(spacing: Theme.Space.s) {
                    MainPipelineDockEntry(items: [singleItem], expanded: false, handoffFlash: nil, onToggle: {})
                    Spacer()
                }
            }
            .padding(Theme.Space.l)
            .frame(width: 390)
            .background(Theme.pageBackground)
            .environment(\.colorScheme, .light)
            .environment(\.locale, Locale(identifier: "zh-Hans")),
            style: .light,
            to: outDir.appendingPathComponent("ios-single-collapsed-light.png")
        )

        try savePNG(
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                MainPipelineDockCard(
                    items: [singleItem],
                    selectedID: singleItem.id,
                    onSelect: { _ in },
                    onOpenTask: { _ in },
                    onSwapRole: { _, _ in },
                    onCollapse: {}
                )
                HStack(spacing: Theme.Space.s) {
                    MainPipelineDockEntry(items: [singleItem], expanded: true, handoffFlash: nil, onToggle: {})
                    Spacer()
                }
            }
            .padding(Theme.Space.l)
            .frame(width: 390)
            .background(Theme.pageBackground)
            .environment(\.colorScheme, .dark)
            .environment(\.locale, Locale(identifier: "zh-Hans")),
            style: .dark,
            to: outDir.appendingPathComponent("ios-single-expanded-dark.png")
        )

        try savePNG(
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                MainPipelineDockCard(
                    items: [reworkItem, singleItem],
                    selectedID: nil,
                    onSelect: { _ in },
                    onOpenTask: { _ in },
                    onSwapRole: { _, _ in },
                    onCollapse: {}
                )
                HStack(spacing: Theme.Space.s) {
                    MainPipelineDockEntry(items: [reworkItem, singleItem], expanded: true, handoffFlash: nil, onToggle: {})
                    Spacer()
                }
            }
            .padding(Theme.Space.l)
            .frame(width: 390)
            .background(Theme.pageBackground)
            .environment(\.colorScheme, .light)
            .environment(\.locale, Locale(identifier: "zh-Hans")),
            style: .light,
            to: outDir.appendingPathComponent("ios-multi-rework-light.png")
        )
    }

    private struct RenderError: Error {}

    private func savePNG<V: View>(_ view: V, style: UIUserInterfaceStyle, to url: URL) throws {
        // Render through a real UIHostingController inside a UIWindow so UIKit-backed
        // ScrollView and Menu (UIButton) controls rasterize identically to device.
        let host = UIHostingController(rootView: view)
        host.overrideUserInterfaceStyle = style
        host.safeAreaRegions = []
        let targetWidth: CGFloat = 390
        let fitting = host.sizeThatFits(in: CGSize(width: targetWidth, height: UIView.layoutFittingExpandedSize.height))
        let size = CGSize(width: targetWidth, height: max(ceil(fitting.height), 120))
        let window: UIWindow
        if let scene = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene }).first {
            window = UIWindow(windowScene: scene)
            window.frame = CGRect(origin: .zero, size: size)
        } else {
            window = UIWindow(frame: CGRect(origin: .zero, size: size))
        }
        window.overrideUserInterfaceStyle = style
        window.backgroundColor = style == .dark ? .black : .white
        window.rootViewController = host
        host.view.frame = window.bounds
        window.makeKeyAndVisible()
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
        let format = UIGraphicsImageRendererFormat()
        format.scale = 2.0
        format.opaque = true
        let renderer = UIGraphicsImageRenderer(size: size, format: format)
        let image = renderer.image { _ in
            window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
        }
        window.isHidden = true
        window.rootViewController = nil
        guard let data = image.pngData() else {
            throw RenderError()
        }
        try data.write(to: url)
    }
}
