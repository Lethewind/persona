import XCTest

/// End-to-end UI tests for the opt-in unfocused composer field hold-to-transcribe setting (#32910):
/// - Off by default (`-ui.holdFieldToTranscribe NO`): holding the unfocused field does not start dictation, keeping
///   100% parity with `main`.
/// - Enabled (`-ui.holdFieldToTranscribe YES`): the empty, unfocused field shows "Hold to transcribe" without a
///   new control; tapping restores the typing prompt. Holding anywhere across the field dictates without
///   auto-sending (with or without a draft), while sliding left drops the words.
/// Runs against `scripts/mock/mock_hub.py` (`TEST_RUNNER_PERSONA_MOCK_HUB`).
final class ComposerFieldHoldUITests: XCTestCase {
    private let main = "server/b2e4d6f8-0000-4000-8000-000000000001"
    private let sampleWords = "voice capsule transcript"
    private var app: XCUIApplication!
    private var hub = ""

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard let mockHub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)")
        }
        hub = mockHub
    }

    override func tearDown() {
        app?.terminate()
        super.tearDown()
    }

    private var field: XCUIElement { app.descendants(matching: .any)["shell-composer-field"].firstMatch }
    private var plus: XCUIElement { app.buttons["shell-composer-add"].firstMatch }

    @MainActor private var draft: String {
        let value = field.value as? String ?? ""
        return value == field.placeholderValue ? "" : value
    }

    @MainActor private func openMain(enabled: Bool, extra: [String] = []) {
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app = XCUIApplication()
        app.launchArguments = [
            "-pairURL", pair,
            "-app.tab", "assistant",
            "-tab", "assistant",
            "-openAssistant", main,
            "-showDictationSample", sampleWords,
            "-ui.holdFieldToTranscribe", enabled ? "YES" : "NO",
        ] + extra
        app.launchPinned()
        XCTAssertTrue(field.waitForExistence(timeout: 30), "composer field missing")
        clearDraftIfNeeded()
    }

    @MainActor private func clearDraftIfNeeded() {
        guard !draft.isEmpty else { return }
        let hide = app.buttons["shell-composer-dismiss-keyboard"].firstMatch
        field.tap()
        _ = hide.waitForExistence(timeout: 5)
        field.coordinate(withNormalizedOffset: CGVector(dx: 0.95, dy: 0.9)).tap()
        field.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: draft.count + 2))
        if hide.exists { hide.tap() }
        sleep(2)
    }

    private func sentMessages() throws -> [String] {
        let data = try Data(contentsOf: URL(string: hub + "/mock/sent")!)
        let json = try JSONSerialization.jsonObject(with: data) as? [String: Any]
        return ((json?["sent"] as? [Any]) ?? []).map { "\($0)" }
    }

    @MainActor private func fieldPoint(_ dx: CGFloat, _ dy: CGFloat, ox: CGFloat = 0, oy: CGFloat = 0) -> XCUICoordinate {
        let frame = field.frame
        return app.coordinate(withNormalizedOffset: .zero)
            .withOffset(CGVector(dx: frame.minX + frame.width * dx + ox, dy: frame.minY + frame.height * dy + oy))
    }

    @MainActor private func leaveUnfocusedDraft(_ words: String) {
        field.tap()
        XCTAssertTrue(app.keyboards.firstMatch.waitForExistence(timeout: 5), "tap did not raise the keyboard")
        field.typeText(words)
        let hide = app.buttons["shell-composer-dismiss-keyboard"].firstMatch
        XCTAssertTrue(hide.waitForExistence(timeout: 5))
        hide.tap()
        XCTAssertTrue(app.keyboards.firstMatch.waitForNonExistence(timeout: 5), "keyboard stayed up")
        XCTAssertEqual(draft, words)
    }

    @MainActor func testLongPressOffAndOptedInPromptOnlyWhileUnfocused() throws {
        let english = ["-AppleLanguages", "(en)", "-AppleLocale", "en_US"]
        openMain(enabled: false, extra: english)
        let offLabel = field.label
        XCTAssertNotEqual(offLabel, "Hold to transcribe")
        let before = try sentMessages().count
        fieldPoint(0.5, 0.5).press(forDuration: 2.0)
        sleep(1)
        XCTAssertEqual(draft, "", "disabled setting must not transcribe on field hold")
        XCTAssertEqual(try sentMessages().count, before, "disabled setting must not send")
        app.terminate()

        openMain(enabled: true, extra: english)
        XCTAssertEqual(field.label, "Hold to transcribe")
        attachPromptScreenshot("hold-to-transcribe-idle")
        XCTAssertTrue(plus.exists && plus.isHittable)
        fieldPoint(0.5, 0.5).tap()
        XCTAssertTrue(app.keyboards.firstMatch.waitForExistence(timeout: 5))
        XCTAssertEqual(field.label, offLabel, "typing should use the normal placeholder")
        attachPromptScreenshot("hold-to-transcribe-focused")
        app.buttons["shell-composer-dismiss-keyboard"].tap()
        XCTAssertTrue(app.keyboards.firstMatch.waitForNonExistence(timeout: 5))
        XCTAssertEqual(field.label, "Hold to transcribe")
    }

    @MainActor private func attachPromptScreenshot(_ name: String) {
        let screenshot = XCTAttachment(screenshot: app.screenshot())
        screenshot.name = name
        screenshot.lifetime = .keepAlways
        add(screenshot)
    }

    @MainActor func testEnabledShortTapOnUnfocusedFieldRaisesKeyboardWithoutDictating() throws {
        openMain(enabled: true)
        let before = try sentMessages().count
        XCTAssertFalse(app.keyboards.firstMatch.exists)
        fieldPoint(0.5, 0.5).tap()
        XCTAssertTrue(app.keyboards.firstMatch.waitForExistence(timeout: 5), "a short tap must focus the field")
        XCTAssertTrue(app.buttons["shell-composer-dismiss-keyboard"].firstMatch.waitForExistence(timeout: 3))
        field.typeText("abc")
        XCTAssertEqual(draft, "abc")
        XCTAssertEqual(try sentMessages().count, before, "a tap must not send")
        clearDraftIfNeeded()
    }

    @MainActor func testEnabledHoldAnywhereAcrossUnfocusedFieldInsertsWithoutSending() throws {
        let points: [(CGFloat, CGFloat, CGFloat, String)] = [
            (0.1, 0.5, 0, "leading"),
            (0.5, 0.5, 0, "center"),
            (0.9, 0.5, 0, "trailing"),
        ]
        for (dx, dy, ox, name) in points {
            openMain(enabled: true)
            let before = try sentMessages().count
            fieldPoint(dx, dy, ox: ox).press(forDuration: 3.0)
            XCTAssertTrue(waitForDraft(sampleWords), "a hold at the field's \(name) did not put the words in the draft: \(draft)")
            XCTAssertEqual(try sentMessages().count, before, "letting go of a hold at \(name) must not send")
            XCTAssertFalse(app.keyboards.firstMatch.exists, "the lift ending a hold must not raise the keyboard (\(name))")
            app.terminate()
        }
    }

    @MainActor func testEnabledHoldOnUnfocusedDraftAppendsAndSlideLeftCancels() throws {
        openMain(enabled: true)
        leaveUnfocusedDraft("draft note")
        let before = try sentMessages().count
        fieldPoint(0.5, 0.5).press(forDuration: 3.0)
        XCTAssertTrue(waitForDraft("draft note " + sampleWords), "the words were not appended: \(draft)")
        XCTAssertEqual(try sentMessages().count, before, "a hold must not send")

        let start = fieldPoint(0.6, 0.5)
        start.press(forDuration: 1.6, thenDragTo: start.withOffset(CGVector(dx: -220, dy: 0)))
        sleep(2)
        XCTAssertEqual(try sentMessages().count, before, "sliding left must cancel without sending")
        XCTAssertEqual(draft, "draft note " + sampleWords, "cancel must leave the existing draft untouched")
        XCTAssertFalse(app.keyboards.firstMatch.exists, "cancel must not raise the keyboard")
        clearDraftIfNeeded()
    }

    @MainActor private func waitForDraft(_ words: String, timeout: TimeInterval = 6) -> Bool {
        let deadline = Date.now.addingTimeInterval(timeout)
        while draft != words, Date.now < deadline { usleep(200_000) }
        return draft == words
    }
}
