import XCTest

/// An .html file previews isolated (#1297): scripts and the network off until the ⋯ menu turns them on.
///   PORT=18785 MOCK_AGENTS=1 MOCK_OFFICE=1 python3 scripts/mock/mock_hub.py &
///   TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:18785 xcodebuild test … -only-testing:PersonaUITests/HTMLFileTests
final class HTMLFileTests: XCTestCase {
    private var app: XCUIApplication!

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] != nil else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_AGENTS=1 MOCK_OFFICE=1 (PERSONA_MOCK_HUB)")
        }
    }

    @MainActor private func shot(_ name: String) {
        let a = XCTAttachment(screenshot: app.screenshot())
        a.name = "html \(name) \(UITestStyle.name)"
        a.lifetime = .keepAlways
        add(a)
    }

    @MainActor func testIsolatedPreview() {
        let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"]!
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-tab", "dev", "-openSession", "macbook/a1f3c2d4-0000-4000-8000-000000000001",
                               "-openFilePath", "docs/报告.html", "-forgetHTMLPreviewChoices", "YES"]
        app.launchPinned()
        XCTAssertTrue(app.descendants(matching: .any)["file-html"].waitForExistence(timeout: 25), "the page did not open")
        let page = app.webViews.firstMatch
        let shown = page.staticTexts["本周降雨"].waitForExistence(timeout: 10)
        shot("first")
        XCTAssertTrue(shown, "the page's text is not there:\n\(app.debugDescription.prefix(3000))")
        XCTAssertFalse(page.staticTexts["脚本运行了"].exists, "a script ran with scripts off")
        let read = app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", "读入了同目录的 2 个文件")).firstMatch
        XCTAssertTrue(read.waitForExistence(timeout: 5), "the style sheet and the picture beside the page were not read in")
        sleep(1)
        shot("off")
        app.buttons["更多"].firstMatch.tap()
        let scripts = app.switches["允许运行脚本"].firstMatch.exists ? app.switches["允许运行脚本"].firstMatch : app.buttons["允许运行脚本"].firstMatch
        XCTAssertTrue(scripts.waitForExistence(timeout: 5), "no 允许运行脚本 in the menu")
        scripts.tap()
        XCTAssertTrue(app.webViews.firstMatch.staticTexts["脚本运行了"].waitForExistence(timeout: 10), "the script did not run once allowed")
        sleep(1)
        shot("scripts")
    }

    /// A page its script builds (#38241): once scripts and the network are on, the script reads the files beside the
    /// page (a JSON file, pictures, a module's import), keeps the chosen tab in localStorage and answers taps; a file
    /// outside the page's folder stays unreadable. Refresh and opening the file again keep both switches on.
    @MainActor func testScriptsReadTheFilesBesideThePage() {
        let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"]!
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-tab", "dev", "-openSession", "macbook/a1f3c2d4-0000-4000-8000-000000000001",
                               "-openFilePath", "docs/改版对比.html", "-forgetHTMLPreviewChoices", "YES"]
        app.launchPinned()
        XCTAssertTrue(app.descendants(matching: .any)["file-html"].waitForExistence(timeout: 25), "the page did not open")
        var page = app.webViews.firstMatch
        XCTAssertTrue(page.staticTexts["脚本没有运行"].waitForExistence(timeout: 10), "the page did not show")
        sleep(1)
        shot("compare off")
        allow("允许运行脚本")
        allow("允许联网")
        page = app.webViews.firstMatch
        let built = page.staticTexts["数据文件：读到 3 页"].waitForExistence(timeout: 15)
        _ = page.staticTexts["图片：加载了 6 张"].waitForExistence(timeout: 10)
        _ = page.staticTexts["目录外的文件：读不到"].waitForExistence(timeout: 5)
        sleep(1)
        shot("compare on")
        XCTAssertTrue(built, "the script could not read the JSON file beside the page:\n\(page.debugDescription.prefix(3000))")
        XCTAssertTrue(page.staticTexts["图片：加载了 6 张"].exists, "the pictures the script set did not load")
        XCTAssertTrue(page.staticTexts["本地存储：可用"].exists, "localStorage threw")
        XCTAssertTrue(page.staticTexts["模块：已加载"].exists, "the module's relative import did not load")
        XCTAssertTrue(page.staticTexts["目录外的文件：读不到"].exists, "a file outside the page's folder was readable")
        page.switches["单图"].firstMatch.tap() // a button with aria-pressed
        XCTAssertTrue(page.staticTexts["当前：单图"].waitForExistence(timeout: 5), "the page's tab did not answer the tap")
        shot("compare tapped")

        app.buttons["更多"].firstMatch.tap()
        let refresh = app.buttons["file-reload"].firstMatch
        XCTAssertTrue(refresh.waitForExistence(timeout: 5), "no Refresh in the menu")
        refresh.tap()
        expectOn("after Refresh")

        app.terminate()
        if let forget = app.launchArguments.firstIndex(of: "-forgetHTMLPreviewChoices") { app.launchArguments.removeSubrange(forget...forget + 1) }
        app.launchPinned()
        XCTAssertTrue(app.descendants(matching: .any)["file-html"].waitForExistence(timeout: 25), "the page did not open again")
        expectOn("opened again")
    }

    /// Turns a switch in the ⋯ menu on.
    @MainActor private func allow(_ name: String) {
        app.buttons["更多"].firstMatch.tap()
        let toggle = app.switches[name].firstMatch
        let item = toggle.waitForExistence(timeout: 3) ? toggle : app.buttons[name].firstMatch
        XCTAssertTrue(item.waitForExistence(timeout: 5), "no \(name) in the menu")
        item.tap()
    }

    /// Both switches still on and the page built by its script again.
    @MainActor private func expectOn(_ when: String) {
        let line = app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH %@", "脚本和网络都已打开")).firstMatch
        let built = app.webViews.firstMatch.staticTexts["数据文件：读到 3 页"].waitForExistence(timeout: 20)
        sleep(1)
        shot("compare \(when)")
        XCTAssertTrue(line.exists, "the switches were turned off \(when)")
        XCTAssertTrue(built, "the page was not built by its script \(when)")
    }
}
