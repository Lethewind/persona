import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Pure presentation projection, deliverable extraction, and inline Return state transitions for iOS To Verify
/// (`user_check`) cards (#23511).
@MainActor
struct ToVerifyPresentationTests {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)

    private func decode<T: Decodable>(_ json: [String: Any]) throws -> T {
        let data = try JSONSerialization.data(withJSONObject: json)
        return try JSON.decoder.decode(T.self, from: data)
    }

    // MARK: - Summary Extraction & Boilerplate Filtering

    @Test func summaryPrefersSupervisorNoteOverBoilerplateVerdict() {
        let supervision = TaskSupervision(
            supervisor: "main",
            state: "user_check",
            reviews: [
                .init(
                    at: now - 300,
                    verdict: "accepted",
                    note: "**Added** inline Return composer and screenshot thumbnails. Verified light and dark layout. Extra third sentence omitted."
                )
            ]
        )
        let ask = TodoAsk(verdict: "Done: Please verify the result", askedAt: "2026-12-07T04:00:00Z")
        let todo = TodoItem(id: "t1", title: "Polish To Verify tray", origin: "main", supervision: supervision, ask: ask)

        let card = ToVerifyPresentation.project(todo: todo, ask: ask, now: now)
        #expect(!card.isBoilerplateSummary)
        #expect(card.summary == "Added inline Return composer and screenshot thumbnails. Verified light and dark layout.")
        #expect(card.foldedSubtitle == card.summary)
    }

    @Test func boilerplateDetectorCoversEnglishChineseAndJapaneseTemplates() {
        let boilerplates = [
            "Done: Please verify the result",
            "✅ Done — please verify!",
            "Please verify",
            "✅ 做完了：请验收结果", // i18n-ignore: hub fixture string
            "已完成，请验收", // i18n-ignore: hub fixture string
            "完了しました：結果を確認してください", // i18n-ignore: hub fixture string
            "   ",
        ]
        for text in boilerplates {
            #expect(ToVerifyPresentation.isBoilerplate(text), "expected boilerplate: \(text)")
        }
        #expect(!ToVerifyPresentation.isBoilerplate("Updated iOS tray cards with PR chips and Return flow."))
        #expect(!ToVerifyPresentation.isBoilerplate("已修复收件箱滑动卡顿并补充单元测试。")) // i18n-ignore: test fixture
    }

    @Test func summaryFallsBackToBoilerplateOnlyWhenNoRichConclusionExists() {
        let ask = TodoAsk(verdict: "Done: Please verify the result", askedAt: "2026-12-07T04:00:00Z")
        let todo = TodoItem(id: "t2", title: "Legacy check", origin: "main",
                            supervision: TaskSupervision(supervisor: "main", state: "user_check"), ask: ask)
        let card = ToVerifyPresentation.project(todo: todo, ask: ask, now: now)
        #expect(card.isBoilerplateSummary)
        #expect(card.summary == "Done: Please verify the result")
    }

    @Test func displayLinesSuppressBoilerplateVerdictWhenDetailExists() {
        let filtered = ToVerifyPresentation.displayLines(
            verdict: "Done: Please verify the result",
            detail: "Shipped PR #412 with dark-mode fixes."
        )
        #expect(filtered.verdict == nil)
        #expect(filtered.detail == "Shipped PR #412 with dark-mode fixes.")

        let deduped = ToVerifyPresentation.displayLines(
            verdict: "Shipped PR #412",
            detail: "Shipped PR #412"
        )
        #expect(deduped.verdict == "Shipped PR #412")
        #expect(deduped.detail == nil)
    }

    // MARK: - Deliverables Projection

    @Test func deliverablesDeduplicatePRsAndProjectDeployDocImagesAndFilesSafely() throws {
        let prArtifact = TaskSupervision.Artifact(
            kind: "pr",
            url: "https://github.com/example/app/pull/42",
            label: "PR #42",
            observedState: "review",
            observedAt: "2026-12-07T04:00:00Z"
        )
        let deployArtifact = TaskSupervision.Artifact(
            kind: "deploy",
            url: "https://staging.example.com/preview",
            label: "Staging build",
            build: "build-108",
            observedState: "included"
        )
        let imageArtifact = TaskSupervision.Artifact(
            kind: "image",
            path: "/tmp/screens/after.png",
            machineID: "mac-1",
            label: "After screenshot"
        )
        let dismissedImage = TaskSupervision.Artifact(
            kind: "image",
            path: "/tmp/screens/dismissed.png",
            machineID: "mac-gone",
            label: "Dismissed host"
        )
        let relativeImage = TaskSupervision.Artifact(
            kind: "image",
            path: "relative/unsafe.png",
            machineID: "mac-1",
            label: "Relative path"
        )
        let fileArtifact = TaskSupervision.Artifact(
            kind: "file",
            path: "/Users/dev/report.md",
            machineID: "mac-1",
            label: "Release report"
        )

        let supervision = TaskSupervision(
            supervisor: "main",
            doneWhen: ["Build green", "Screenshots checked"],
            state: "user_check",
            reviews: [
                .init(
                    verdict: "accepted",
                    checks: [
                        .init(criterion: "Build green", met: true, evidence: "CI passed", artifacts: [prArtifact, deployArtifact]),
                        .init(criterion: "Screenshots checked", met: true, evidence: "Attached", artifacts: [imageArtifact, dismissedImage, relativeImage, fileArtifact]),
                    ],
                    note: "Ready to verify"
                )
            ]
        )
        let ask = TodoAsk(
            verdict: "Done: Please verify the result",
            askedAt: "2026-12-07T04:05:00Z",
            link: "javascript:alert(1)",
            links: [
                TodoCardLink(label: "Design spec", url: "https://docs.example.com/docs/spec.md", kind: .report),
                TodoCardLink(label: "Bad creds", url: "https://user:pass@example.com/secret"),
            ],
            visualEvidence: TodoAsk.VisualEvidence(
                screenshots: [
                    .init(label: "Dark mode", caption: "iPhone 16 Pro", previewURL: "https://cdn.example.com/dark.png"),
                    .init(label: "Unsafe", previewURL: "file:///etc/passwd"),
                ],
                links: []
            )
        )
        var todo = TodoItem(
            id: "t-deliv",
            title: "Ship tray UX",
            origin: "main",
            agents: [
                TodoItem.Agent(machineID: "mac-1", sessionID: "s1", cwd: "/Users/dev"),
                TodoItem.Agent(machineID: "mac-gone", sessionID: "s2", dismissedAt: now),
            ],
            prURL: "https://github.com/example/app/pull/42/",
            prStatus: TodoPRStatus(url: "https://github.com/example/app/pull/42/files", state: "merged"),
            supervision: supervision,
            ask: ask
        )
        todo.otherPRs = [TodoPRStatus(url: "https://github.com/example/app/pull/43", state: "open", conflicts: true)]

        let card = ToVerifyPresentation.project(todo: todo, ask: ask, group: "hub-a", now: now)
        #expect(!card.deliverables.isEmpty)

        // Images: machine-bound image on active agent + safe remote visual evidence screenshot only.
        #expect(card.deliverables.images.count == 2)
        #expect(card.deliverables.images.map(\.label) == ["After screenshot", "Dark mode"])
        if case .machineFile(let ref) = card.deliverables.images[0].source {
            #expect(ref.group == "hub-a" && ref.machineID == "mac-1" && ref.path == "/tmp/screens/after.png")
        } else {
            Issue.record("expected machine file source for local image artifact")
        }

        // Files: only active agent's absolute path.
        #expect(card.deliverables.files.map(\.label) == ["Release report"])

        // Links: PR #42 deduplicated and upgraded to merged, Staging deploy, PR #43 conflicts, Design spec doc.
        #expect(card.deliverables.links.map(\.label) == ["PR #42", "Staging build", "PR #43", "Design spec"])
        #expect(card.deliverables.links[0].kind == .pr && card.deliverables.links[0].tone == .positive)
        #expect(card.deliverables.links[1].kind == .deploy && card.deliverables.links[1].tone == .positive)
        #expect(card.deliverables.links[2].kind == .pr && card.deliverables.links[2].tone == .danger)
        #expect(card.deliverables.links[3].kind == .doc)

        // Folded criteria checklist counts.
        let criteria = try #require(card.criteria)
        #expect(criteria.metCount == 2)
        #expect(criteria.totalCount == 2)
        #expect(criteria.items.count == 2)
    }

    // MARK: - Return Routing & Reason Normalization

    @Test func returnRouteSelectsVerificationFeedbackAndTaskFeedback() {
        let returnable = TaskSupervision.Criterion(
            criterion: "Dark mode contrast passes",
            state: "met",
            review: .init(revision: "rev-1", actions: ["pass", "return"])
        )
        let supervision = TaskSupervision(supervisor: "main", state: "user_check", criteria: [returnable])
        let ask = TodoAsk(verdict: "Ready", askedAt: "2026-12-07T04:00:00Z")
        let todo = TodoItem(id: "t-ret", title: "Verify UI", origin: "main", supervision: supervision, ask: ask)

        // Criteria evidence is read-only: Return always goes through verification feedback.
        let feedbackRoute = ToVerifyPresentation.returnRoute(todo: todo, ask: ask, features: [])
        #expect(feedbackRoute == .verificationFeedback(conversation: "main", askedAt: "2026-12-07T04:00:00Z"))

        // Legacy capability flag no longer changes the route.
        let legacyRoute = ToVerifyPresentation.returnRoute(todo: todo, ask: ask, features: ["todo_criterion_review"])
        #expect(legacyRoute == .verificationFeedback(conversation: "main", askedAt: "2026-12-07T04:00:00Z"))

        // With goal_review -> task-level verification feedback.
        var goalTodo = todo
        goalTodo.goalReview = TodoGoalReview(text: "Ship polished layout")
        let goalRoute = ToVerifyPresentation.returnRoute(todo: goalTodo, ask: ask, features: ["todo_criterion_review"])
        #expect(goalRoute == .verificationFeedback(conversation: "main", askedAt: "2026-12-07T04:00:00Z"))

        // Without ask (recovered/legacy user_check) -> task feedback route.
        let taskOnlyRoute = ToVerifyPresentation.returnRoute(todo: todo, ask: nil, features: [])
        #expect(taskOnlyRoute == .taskFeedback(conversation: "main"))

        // Without origin -> nil.
        let orphan = TodoItem(id: "t-orphan", title: "Manual", origin: nil, supervision: TaskSupervision(state: "user_check"))
        #expect(ToVerifyPresentation.returnRoute(todo: orphan, ask: nil, features: []) == nil)
    }

    @Test func normalizedReasonUsesFallbackWhenBlankAndClampsLongFeedback() {
        let fallback = "Returned for rework"
        #expect(ToVerifyPresentation.normalizedReason("   \n ", fallback: fallback) == fallback)
        #expect(ToVerifyPresentation.normalizedReason("  Fix padding  ", fallback: fallback) == "Fix padding")
        let long = String(repeating: "a", count: 1200)
        #expect(ToVerifyPresentation.normalizedReason(long, fallback: fallback).count == ToVerifyPresentation.maxReturnReasonLength)
    }

    // MARK: - Return Flow State Transitions

    private final class Recorder {
        var verificationCalls: [(conversation: String, todoID: String, askedAt: String, text: String)] = []
        var taskCalls: [(conversation: String, todoID: String, text: String)] = []
        var reloads = 0
    }

    @Test func returnWithBlankOptionalReasonSendsDefaultAndSettles() async {
        let rec = Recorder()
        let model = ToVerifyReturnActions(
            sendVerificationFeedback: { conv, id, askedAt, text, _ in
                rec.verificationCalls.append((conv, id, askedAt, text))
            },
            sendTaskFeedback: { _, _, _, _ in },
            reloadTodos: { rec.reloads += 1 }
        )
        let key = ToVerifyReturnActions.key(todoID: "t1", round: "r1", group: "")
        model.open(key)
        #expect(model.isOpen(key))
        await model.submit(
            key: key,
            todoID: "t1",
            group: "",
            route: .verificationFeedback(conversation: "main", askedAt: "r1"),
            defaultReason: "Default rework note"
        )
        #expect(rec.verificationCalls.count == 1)
        #expect(rec.verificationCalls[0].text == "Default rework note")
        #expect(model.outcome(key) == .returned(delivered: true))
        #expect(!model.isOpen(key))
        #expect(rec.reloads == 1)

        // Settled round ignores duplicate submit.
        await model.submit(
            key: key,
            todoID: "t1",
            group: "",
            route: .verificationFeedback(conversation: "main", askedAt: "r1"),
            defaultReason: "Default rework note"
        )
        #expect(rec.verificationCalls.count == 1)
    }

    @Test func feedbackReturnHandles409AsAlreadyHandledAndPreservesDraftOnFailure() async {
        let rec = Recorder()
        let conflictModel = ToVerifyReturnActions(
            sendVerificationFeedback: { _, _, _, _, _ in
                throw APIError(status: 409, message: "Already handled")
            },
            sendTaskFeedback: { _, _, _, _ in },
            reloadTodos: { rec.reloads += 1 }
        )
        let key = ToVerifyReturnActions.key(todoID: "t2", round: "r2", group: "")
        conflictModel.open(key)
        conflictModel.setDraft("Needs darker contrast", for: key)

        await conflictModel.submit(
            key: key,
            todoID: "t2",
            group: "",
            route: .verificationFeedback(conversation: "main", askedAt: "r2")
        )
        #expect(conflictModel.outcome(key) == .alreadyHandled)
        #expect(conflictModel.draft(key).isEmpty)
        #expect(!conflictModel.isOpen(key))
        #expect(rec.reloads == 1)
    }

    @Test func transientErrorPreservesDraftAndAllowsRetry() async {
        final class Attempts { var count = 0 }
        let attempts = Attempts()
        let rec = Recorder()
        let model = ToVerifyReturnActions(
            sendVerificationFeedback: { _, _, _, _, _ in },
            sendTaskFeedback: { conv, id, text, _ in
                attempts.count += 1
                if attempts.count == 1 { throw APIError(status: 503, message: "Hub busy") }
                rec.taskCalls.append((conv, id, text))
            },
            reloadTodos: { rec.reloads += 1 }
        )
        let key = ToVerifyReturnActions.key(todoID: "t4", round: nil, group: "")
        let route = ToVerifyPresentation.ReturnRoute.taskFeedback(conversation: "main")
        model.open(key)
        model.setDraft("Please rerun iPad layout", for: key)

        await model.submit(key: key, todoID: "t4", group: "", route: route)
        if case .failed? = model.outcome(key) {
            // expected
        } else {
            Issue.record("expected .failed on 503")
        }
        #expect(model.draft(key) == "Please rerun iPad layout", "draft stays for retry")
        #expect(rec.reloads == 0)

        await model.submit(key: key, todoID: "t4", group: "", route: route)
        #expect(model.outcome(key) == .returned(delivered: true))
        #expect(model.draft(key).isEmpty)
        #expect(rec.taskCalls.count == 1)
        #expect(rec.taskCalls[0].text.contains("Please rerun iPad layout"))
        #expect(rec.reloads == 1)
    }

    @Test func passDirectlyCompletesAsklessUserCheckTodo() async {
        final class Box {
            var completed: [String] = []
            var reloaded = 0
        }
        let hub = FakeHub()
        let box = Box()
        let actions = BriefActions(
            api: { _ in hub.client },
            failed: { _ in Issue.record("unexpected failure") },
            taken: { box.reloaded += 1 },
            complete: { id, _ in box.completed.append(id) }
        )
        await actions.passDirectly(todoID: "todo_check", group: "")
        #expect(box.completed == ["todo_check"])
        #expect(box.reloaded == 1)
        #expect(actions.outcome(accepting: "todo_check", askedAt: nil, group: "") == .taken(.accept))

        // Second tap is a no-op once accepted.
        await actions.passDirectly(todoID: "todo_check", group: "")
        #expect(box.completed.count == 1)
    }

    // MARK: - Wire Decoding Compatibility

    @Test func lenientDecodingReadsDeliverableArtifactsGoalReviewAndVisualEvidence() throws {
        let todo: TodoItem = try decode([
            "id": "todo_wire",
            "title": "Verify wire",
            "origin": "main",
            "agents": [["machine_id": "m1", "session_id": "s1", "dismissed_at": "2026-12-07T01:00:00Z"]],
            "goal_review": [
                "text": "Keep tray calm",
                "checked": true,
                "met": true,
                "evidence": "Verified on simulator",
                "artifacts": [["kind": "deploy", "url": "https://app.example.com", "build": "v2"]],
            ],
            "supervision": [
                "supervisor": "main",
                "state": "user_check",
                "done_when": ["Check A"],
                "criteria": [[
                    "criterion": "Check A",
                    "state": "met",
                    "evidence": "All green",
                    "artifacts": [["kind": "pr", "url": "https://github.com/example/repo/pull/9", "observed_state": "merged"]],
                    "review": ["revision": "rev-9", "actions": ["pass", "return"]],
                ]],
                "reviews": [[
                    "verdict": "accepted",
                    "reason": "Clean diff",
                    "note": "Ready for review",
                    "checks": [["criterion": "Check A", "met": true, "artifacts": [["kind": "url", "url": "https://docs.example.com"]]]],
                ]],
            ],
            "ask": [
                "asked_at": "2026-12-07T02:00:00Z",
                "verdict": "Done: Please verify the result",
                "visual_evidence": [
                    "screenshots": [["label": "After", "preview_url": "https://cdn.example.com/after.png"]],
                    "links": [["label": "Preview", "url": "https://preview.example.com", "kind": "preview"]],
                ],
            ],
        ])

        #expect(todo.agents.first?.isDismissed == true)
        #expect(todo.goalReview?.text == "Keep tray calm")
        #expect(todo.goalReview?.artifacts?.first?.build == "v2")
        #expect(todo.supervision?.criteria.first?.review?.revision == "rev-9")
        #expect(todo.supervision?.reviews.first?.reason == "Clean diff")
        #expect(todo.supervision?.reviews.first?.checks.first?.artifacts.first?.url == "https://docs.example.com")
        #expect(todo.ask?.visualEvidence?.screenshots.first?.label == "After")
        #expect(todo.ask?.visualEvidence?.links.first?.kind == .preview)
    }

    @Test func projectsAcceptanceRecheckOntoCardAndFoldedSubtitle() throws {
        let recheck = TaskSupervision.AcceptanceRecheck(reason: "repository", queued: true)
        let todo = TodoItem(
            id: "todo_recheck",
            title: "Ship release",
            supervision: TaskSupervision(supervisor: "main", state: "user_check", acceptanceRecheck: recheck)
        )
        let card = ToVerifyPresentation.project(todo: todo, ask: nil)
        #expect(card.acceptanceRecheck == recheck)
        #expect(card.foldedSubtitle == recheck.headline)
    }

    @Test func deliveryChangedRefusalEntersRecheckStateWithoutGlobalToastAndInlineErrorsStayOnCard() async {
        final class Box {
            var toasts: [String] = []
            var reloads = 0
        }
        let hub = FakeHub()
        hub.on("POST", "/api/v1/todos/todo_rc/accept") { _ in
            throw APIError(status: 422, message: "Delivery changed", fields: ["code": "todo_accept_delivery_changed"])
        }
        hub.on("POST", "/api/v1/todos/todo_err/accept") { _ in
            throw APIError(status: 503, message: "Storage busy")
        }
        let box = Box()
        let actions = BriefActions(
            api: { _ in hub.client },
            failed: { box.toasts.append($0) },
            taken: { box.reloads += 1 }
        )
        let seenAt = Date(timeIntervalSince1970: 1_700_000_000)
        let recheckRow = BriefBody.Row(id: "todo_rc", title: "Release", askedAt: "2026-12-13T08:00:00Z")
        await actions.accept(recheckRow, group: "", inlineError: true, supervisionUpdatedAt: seenAt)
        #expect(box.toasts.isEmpty)
        #expect(box.reloads == 1)
        #expect(actions.isAwaitingRecheck(accepting: "todo_rc", askedAt: recheckRow.askedAt, group: "", supervisionUpdatedAt: seenAt))
        // A newer supervision update clears stale local recheck waiting.
        #expect(!actions.isAwaitingRecheck(accepting: "todo_rc", askedAt: recheckRow.askedAt, group: "", supervisionUpdatedAt: seenAt.addingTimeInterval(5)))

        let errRow = BriefBody.Row(id: "todo_err", title: "Release", askedAt: "2026-12-13T08:00:00Z")
        await actions.accept(errRow, group: "", inlineError: true)
        #expect(box.toasts.isEmpty)
        #expect(actions.inlineError(accepting: "todo_err", askedAt: errRow.askedAt, group: "") != nil)
        actions.clearInlineError(accepting: "todo_err", askedAt: errRow.askedAt, group: "")
        #expect(actions.inlineError(accepting: "todo_err", askedAt: errRow.askedAt, group: "") == nil)
    }
}
