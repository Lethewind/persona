import XCTest

/// Settings › Default Permissions' editor sheets leave through the shared ✕ (#36132) against the loopback mock hub: with
/// nothing changed the ✕ closes at once; after a changed choice it asks "Discard Unsaved Changes?", Keep Editing stays
/// and Discard Changes closes without saving.
final class AgentPermissionsEditorCloseUITests: XCTestCase {
    @MainActor private var app: XCUIApplication!

    override func setUpWithError() throws { continueAfterFailure = false }

    private func hub() throws -> String {
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"],
              let url = URL(string: hub), url.scheme == "http", url.host == "127.0.0.1" else {
            throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)")
        }
        return hub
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

    @MainActor func testEditorSheetAsksBeforeDroppingAChangedChoice() throws {
        let hub = try hub()
        for look in ["light", "dark"] {
            app = XCUIApplication()
            let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
            app.launchArguments = ["-pairURL", pair, "-app.tab", "assistant", "-openAssistantPage", "defaultPermissions",
                                   "-ui.scheme", look]
            app.launchPinned()
            HomeScreen.dismissIconNote()

            // Persona's own permissions list the main chat's purpose at the page's end; other buttons named after the
            // main chat (the top bar's) sit higher, so the row is the lowest hittable one once it scrolled above the tabs.
            let named = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@", "主对话"))
            XCTAssertTrue(named.firstMatch.waitForExistence(timeout: 20), "Persona's own permissions list no main chat row")
            app.swipeUp()
            app.swipeUp()
            let row = try XCTUnwrap(named.allElementsBoundByIndex.filter(\.isHittable).max { $0.frame.minY < $1.frame.minY },
                                    "the main chat row is not hittable")
            RunLoop.current.run(until: Date().addingTimeInterval(1.0)) // a tap while the list still glides only stops it
            row.tap()
            let close = app.buttons["sheet-close"]
            if !close.waitForExistence(timeout: 5) { row.tap() }
            XCTAssertTrue(close.waitForExistence(timeout: 10), "the editor sheet has no shared close")
            XCTAssertFalse(app.buttons["Cancel"].exists || app.buttons["取消"].exists, "the editor sheet still has its own Cancel")
            close.tap() // nothing changed: it closes at once
            XCTAssertTrue(close.waitForNonExistence(timeout: 5), "an unchanged editor did not close")

            row.tap()
            XCTAssertTrue(close.waitForExistence(timeout: 10))
            let picker = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@", "工具权限")).firstMatch
            XCTAssertTrue(picker.waitForExistence(timeout: 5), "the editor has no permission picker")
            picker.tap()
            let full = app.buttons["完全访问"].firstMatch
            XCTAssertTrue(full.waitForExistence(timeout: 5), "the picker offers no Full access")
            full.tap()
            RunLoop.current.run(until: Date().addingTimeInterval(0.6))
            shot("agent-permissions-sheet-" + look)
            close.tap()
            let discard = app.buttons["放弃修改"]
            XCTAssertTrue(discard.waitForExistence(timeout: 5), "a changed choice closed without asking")
            RunLoop.current.run(until: Date().addingTimeInterval(0.6))
            shot("agent-permissions-discard-" + look)
            // iOS 26 draws the confirmation as a popover whose Keep Editing is a tap outside it.
            let keep = app.buttons["继续编辑"]
            if keep.exists { keep.tap() } else { app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.15)).tap() }
            XCTAssertTrue(discard.waitForNonExistence(timeout: 5), "the confirmation did not go away")
            XCTAssertTrue(close.exists, "Keep Editing left the editor")
            close.tap()
            XCTAssertTrue(discard.waitForExistence(timeout: 5))
            discard.tap()
            XCTAssertTrue(close.waitForNonExistence(timeout: 5), "Discard Changes did not close the editor")
            app.terminate()
        }
    }
}
