import XCTest

/// Launch with a synthetic mock hub offering the desktop fixture and Settings v2: `MOCK_COMPUTER=ready MOCK_SCREEN=fake
/// MOCK_MANAGERS=0` (the hub's own machines, so the Computers pane offers Open Screen on MacBook and its sign-in keeps
/// me / mock-pass; PERSONA_PROFILE_HUB / PERSONA_MOCK_HUB).
final class AssistantProfileHubUITests: XCTestCase {
    private var hub: String!

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_PROFILE_HUB"] else {
            throw XCTSkip("needs the synthetic assistant profile hub")
        }
        self.hub = hub
    }

    @MainActor private func launch(_ area: String = "assistant", page: String? = "profile", extra: [String] = []) -> XCUIApplication {
        let app = XCUIApplication()
        let url = hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)!
        app.launchArguments = ["-pairURL", "persona://pair?url=\(url)&token=mock",
                               "-tab", area, "-dev.openChat", "",
                               "-AppleLanguages", "(en)", "-AppleLocale", "en_US"] + extra
        if let page { app.launchArguments += ["-openAssistantPage", page] }
        app.launchPinned()
        return app
    }

    @MainActor func testProfileTabsAndEditors() {
        let app = launch()
        XCTAssertTrue(app.buttons["assistant-profile-avatar"].firstMatch.waitForExistence(timeout: 20))
        XCTAssertTrue(app.buttons["assistant-profile-routines"].firstMatch.waitForExistence(timeout: 10))
        select("trust", in: app)
        XCTAssertTrue(element("assistant-standing-authorizations", in: app).exists)
        element("assistant-profile-default-permissions", in: app).tap()
        XCTAssertTrue(app.navigationBars["Default Permissions"].waitForExistence(timeout: 10))
        app.navigationBars.buttons.firstMatch.tap()
        select("persona", in: app)
        element("assistant-profile-about-me", in: app).tap()
        XCTAssertTrue(app.navigationBars["About Me"].waitForExistence(timeout: 10))
        let editor = app.textViews.firstMatch
        XCTAssertTrue(editor.waitForExistence(timeout: 5))
        editor.tap()
        editor.typeText("\nUse a short daily briefing.")
        app.navigationBars.buttons["Save"].firstMatch.tap()
        XCTAssertTrue(app.navigationBars.buttons["Save"].waitForExistence(timeout: 5))
        app.navigationBars.buttons.firstMatch.tap()
        element("assistant-profile-memory", in: app).tap()
        XCTAssertTrue(app.navigationBars["Memory"].waitForExistence(timeout: 10))
    }

    @MainActor func testSettingsOpensThePersonaSectionDirectly() {
        let app = launch("settings", page: nil)
        let assistant = element("settings-v2-category-assistant", in: app)
        XCTAssertTrue(assistant.waitForExistence(timeout: 20))
        assistant.tap()
        let avatar = element("assistant-profile-avatar", in: app)
        XCTAssertTrue(avatar.waitForExistence(timeout: 20))
        XCTAssertTrue(element("assistant-profile-about-me", in: app).waitForExistence(timeout: 10))
        XCTAssertTrue(element("assistant-profile-memory", in: app).exists)
        XCTAssertEqual(app.buttons.matching(identifier: "assistant-profile-avatar").count, 1)
        avatar.tap()
        XCTAssertTrue(app.navigationBars["Avatar"].waitForExistence(timeout: 10))
    }

    @MainActor func testLargestTextKeepsTheTabsNamedAndStacksTheCovers() {
        let app = launch("settings", page: "assistant",
                         extra: ["-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryAccessibilityXXXL"])
        let computers = app.buttons["assistant-profile-tab-computers"].firstMatch
        XCTAssertTrue(computers.waitForExistence(timeout: 20))
        XCTAssertEqual(computers.label, "Computers & Live Screen")
        let aboutMe = element("assistant-profile-about-me", in: app)
        let memory = element("assistant-profile-memory", in: app)
        XCTAssertTrue(aboutMe.waitForExistence(timeout: 10))
        XCTAssertTrue(memory.waitForExistence(timeout: 10))
        XCTAssertGreaterThanOrEqual(memory.frame.minY, aboutMe.frame.maxY)
    }

    @MainActor func testOpenScreenSignsInThenShowsThePreview() {
        let app = launch(extra: ["-openScreenFresh", "YES"])
        select("computers", in: app)
        let open = app.buttons["assistant-profile-open-screen"].firstMatch
        XCTAssertTrue(open.waitForExistence(timeout: 20))
        XCTAssertTrue(element("assistant-profile-screen-placeholder", in: app).exists)
        open.tap()
        let password = app.secureTextFields["vnc-password"].firstMatch
        XCTAssertTrue(password.waitForExistence(timeout: 20))
        let account = app.textFields["vnc-account"].firstMatch
        if (account.value as? String) != "me" {
            account.tap()
            if let text = account.value as? String, !text.isEmpty, text != account.placeholderValue {
                account.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: text.count))
            }
            account.typeText("me")
        }
        password.tap()
        password.typeText("mock-pass\n")
        let close = app.buttons["screen-close"].firstMatch
        XCTAssertTrue(close.waitForExistence(timeout: 15))
        XCTAssertTrue(password.waitForNonExistence(timeout: 15))
        close.tap()
        let preview = element("assistant-profile-screen-preview", in: app)
        XCTAssertTrue(preview.waitForExistence(timeout: 20))
        select("activity", in: app)
        XCTAssertTrue(preview.waitForNonExistence(timeout: 5))
    }

    @MainActor private func select(_ section: String, in app: XCUIApplication) {
        let button = app.buttons["assistant-profile-tab-\(section)"].firstMatch
        XCTAssertTrue(button.waitForExistence(timeout: 15))
        button.tap()
    }

    @MainActor private func element(_ id: String, in app: XCUIApplication) -> XCUIElement {
        app.descendants(matching: .any).matching(identifier: id).firstMatch
    }
}

extension XCUIApplication {
    @MainActor func openAssistantProfileChatSettings() {
        let persona = buttons["assistant-profile-tab-persona"].firstMatch
        XCTAssertTrue(persona.waitForExistence(timeout: 15))
        persona.tap()
        let preferences = descendants(matching: .any)["assistant-profile-preferences"].firstMatch
        for _ in 0..<6 where !preferences.isHittable { swipeUp(velocity: .slow) }
        XCTAssertTrue(preferences.isHittable)
        preferences.tap()
    }
}
