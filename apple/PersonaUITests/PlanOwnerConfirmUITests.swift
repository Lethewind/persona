import XCTest

/// The owner's own confirmation of an unverified plan task (#36342) against the loopback mock hub started with
/// MOCK_TASKS=1 MOCK_PLAN_UNVERIFIED=1: the open plan's one task (Full access through a Claude Code wrapper) says the
/// permission couldn't be verified and offers "I confirm — start with Full access"; the press starts it with
/// confirm_unverified naming that row. Under MOCK_PLAN_UNVERIFIED=plain (a hub without owner_confirmable) the row only
/// says it couldn't verify.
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
}
