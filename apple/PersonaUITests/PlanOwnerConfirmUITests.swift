import XCTest

/// The owner's own confirmation of an unverified plan task (#36342) against the loopback mock hub started with
/// MOCK_TASKS=1 MOCK_PLAN_UNVERIFIED=1: the open plan's one task (Full access through a Claude Code wrapper) says the
/// permission couldn't be verified and offers "I confirm — start with Full access"; the press starts it with
/// confirm_unverified naming that row. Under MOCK_PLAN_UNVERIFIED=plain (a hub without owner_confirmable) the row only
/// says it couldn't verify. Under MOCK_PLAN_UNVERIFIED=causes the plan's three rows are unverified for another
/// unverified_cause each and none is confirmable: each says why it can't start and what to do.
final class PlanOwnerConfirmUITests: XCTestCase {
    @MainActor private var app: XCUIApplication!

    override func setUpWithError() throws { continueAfterFailure = false }

    private func hub() throws -> String {
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"],
              let url = URL(string: hub), url.scheme == "http", url.host == "127.0.0.1" else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_TASKS=1 MOCK_PLAN_UNVERIFIED=1|plain (PERSONA_MOCK_HUB)")
        }
        return hub
    }

    private func object(_ hub: String, _ path: String, post: Bool = false) throws -> [String: Any] {
        var request = URLRequest(url: URL(string: hub + path)!)
        request.setValue("Bearer mock", forHTTPHeaderField: "Authorization")
        if post {
            request.httpMethod = "POST"
            request.httpBody = Data("{}".utf8)
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        var result: Data?
        let done = DispatchSemaphore(value: 0)
        URLSession.shared.dataTask(with: request) { data, _, _ in result = data; done.signal() }.resume()
        _ = done.wait(timeout: .now() + 10)
        return try XCTUnwrap(JSONSerialization.jsonObject(with: XCTUnwrap(result)) as? [String: Any])
    }

    @MainActor private func shot(_ name: String) {
        let screenshot = app.screenshot()
        let attachment = XCTAttachment(screenshot: screenshot)
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
        if let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] {
            try? screenshot.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent(name + ".png"))
        }
    }

    /// Scrolls the main conversation until `element` sits in the middle of the screen.
    @MainActor private func reveal(_ element: XCUIElement) -> Bool {
        for _ in 0..<16 {
            let y = element.frame.midY
            if element.isHittable && y > app.frame.height * 0.25 && y < app.frame.height * 0.65 { return true }
            let below = element.frame == .zero || y > app.frame.midY
            let from = app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: below ? 0.70 : 0.30))
            let to = app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: below ? 0.62 : 0.38))
            from.press(forDuration: 0.1, thenDragTo: to)
        }
        let y = element.frame.midY
        return element.isHittable && y > app.frame.height * 0.25 && y < app.frame.height * 0.65
    }

    @MainActor func testOwnerConfirmsAnUnverifiedTaskAndStartsIt() throws {
        let hub = try hub()
        let preview = try object(hub, "/api/v1/task-plans/plan_mock_3/permission-preview", post: true)
        let row = try XCTUnwrap((preview["permissions"] as? [[String: Any]])?.first)
        guard row["reason"] as? String == "unverified" else {
            throw XCTSkip("the mock was not started with MOCK_PLAN_UNVERIFIED=1|plain")
        }
        let confirmable = row["owner_confirmable"] as? Bool == true

        for look in ["light", "dark"] {
            app = XCUIApplication()
            let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
            app.launchArguments = ["-pairURL", pair, "-openChatsFresh", "YES", "-openAssistant",
                                   "server/b2e4d6f8-0000-4000-8000-000000000001", "-app.tab", "assistant", "-ui.scheme", look]
            app.launchPinned()
            HomeScreen.dismissIconNote()

            let task = app.descendants(matching: .any)["清理旧的发布脚本"]
            for _ in 0..<12 where !task.isHittable { app.swipeDown() } // the plan sits above the newest items
            XCTAssertTrue(task.waitForExistence(timeout: 15), "the open plan never rendered")
            HomeScreen.dismissIconNote()
            let unverified = app.descendants(matching: .any).matching(identifier: "plan.task.permission.blocked").firstMatch // a Label: icon and text
            XCTAssertTrue(unverified.waitForExistence(timeout: 15), "the unverified task has no permission note")
            let confirm = app.buttons["plan.task.permission.confirm"]
            if confirmable {
                XCTAssertTrue(confirm.waitForExistence(timeout: 10), "an owner_confirmable row offers no confirmation")
                XCTAssertTrue(["我确认，用完全访问启动", "I confirm — start with Full access"].contains(confirm.label), confirm.label)
                XCTAssertTrue(reveal(confirm), "the confirmation never entered the viewport")
            } else {
                XCTAssertTrue(reveal(unverified), "the permission note never entered the viewport")
                XCTAssertFalse(confirm.exists, "a hub without owner_confirmable must not offer the confirmation")
            }
            RunLoop.current.run(until: Date().addingTimeInterval(0.8)) // the settled scroll position, not an animation frame
            shot((confirmable ? "plan-owner-confirm-" : "plan-owner-confirm-plain-") + look)

            if look == "light" || !confirmable {
                app.terminate() // keep the plan open for the next appearance
                continue
            }
            confirm.tap()
            let deadline = Date.now.addingTimeInterval(15)
            var sent: [Int]?
            while Date.now < deadline, sent == nil {
                let requests = (try? object(hub, "/mock/plan-starts"))?["requests"] as? [[String: Any]]
                sent = requests?.last?["confirm_unverified"] as? [Int]
                if sent == nil { usleep(200_000) }
            }
            XCTAssertEqual(sent, [0], "the press must start the plan with confirm_unverified naming the confirmed row")
        }
    }

    @MainActor func testUnverifiedRowsSayWhyAndWhatToDo() throws {
        let hub = try hub()
        let preview = try object(hub, "/api/v1/task-plans/plan_mock_3/permission-preview", post: true)
        let causes = (preview["permissions"] as? [[String: Any]])?.compactMap { $0["unverified_cause"] as? String } ?? []
        guard causes == ["agent_unknown", "computer_offline", "target_unresolved"] else {
            throw XCTSkip("the mock was not started with MOCK_PLAN_UNVERIFIED=causes")
        }
        for look in ["light", "dark"] {
            app = XCUIApplication()
            let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
            app.launchArguments = ["-pairURL", pair, "-openChatsFresh", "YES", "-openAssistant",
                                   "server/b2e4d6f8-0000-4000-8000-000000000001", "-app.tab", "assistant", "-ui.scheme", look]
            app.launchPinned()
            HomeScreen.dismissIconNote()

            let task = app.descendants(matching: .any)["清理旧的发布脚本"]
            for _ in 0..<12 where !task.isHittable { app.swipeDown() } // the plan sits above the newest items
            XCTAssertTrue(task.waitForExistence(timeout: 15), "the open plan never rendered")
            HomeScreen.dismissIconNote()
            let next = app.staticTexts.matching(identifier: "plan.task.permission.next")
            XCTAssertTrue(next.firstMatch.waitForExistence(timeout: 15), "an unverified row says nothing about what to do")
            XCTAssertFalse(app.buttons["plan.task.permission.confirm"].exists, "no row of this plan is confirmable")
            let edit = app.buttons.matching(NSPredicate(format: "label IN %@", ["改一下", "Edit"])).firstMatch
            XCTAssertTrue(edit.exists, "the card has no Edit button")
            XCTAssertEqual(next.count, 3, "every unverified row says what to do")
            for i in 0..<next.count {
                XCTAssertTrue(next.element(boundBy: i).label.contains(edit.label), "row \(i + 1) names another button: \(next.element(boundBy: i).label)")
            }
            XCTAssertTrue(reveal(next.element(boundBy: 0)), "the first row's note never entered the viewport")
            RunLoop.current.run(until: Date().addingTimeInterval(0.8))
            shot("plan-unverified-causes-1-" + look)
            XCTAssertTrue(reveal(next.element(boundBy: 2)), "the last row's note never entered the viewport")
            RunLoop.current.run(until: Date().addingTimeInterval(0.8))
            shot("plan-unverified-causes-2-" + look)
            app.terminate()
        }
    }
}
