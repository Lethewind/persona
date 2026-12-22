import XCTest

/// The Tab Bar layout on an iPhone (#24480, docs/apple/ios.md「Tab Bar layout」): the places lie along the system tab
/// bar (#26806), Assistant, Agents and More, with no Assistant | Agents switch over the chat, which hides the bar; More is every page of the user's
/// navigation as cards, and the first screen offers the way back to the old navigation. Against
/// scripts/mock/mock_hub.py (PERSONA_MOCK_HUB), on an iPhone simulator. TEST_RUNNER_PERSONA_SHOTS=<dir> keeps screenshots.
final class TabBarLayoutTests: XCTestCase {
    private var app: XCUIApplication!
    private var hub = ""

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard UIDevice.current.userInterfaceIdiom == .phone else { throw XCTSkip("iPhone only") }
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)")
        }
        self.hub = hub
    }

    /// `-app.navigation tabs` pins the layout; `notice` leaves the first-screen notice unseen (nothing picked is what
    /// brings it, so the pin and the notice's own switch are set apart).
    /// `layout`: what `-app.navigation` is given, or nil to pass none. A launch argument lives in UserDefaults'
    /// argument domain, which outranks what the app writes, so a layout the launch pins cannot be changed while the
    /// app runs (`SidebarLayoutPhoneTests` says the same): a test of Switch Back passes none and lets nothing-picked
    /// be the Tab Bar, which a phone reads it as.
    @MainActor private func launch(_ extra: [String] = [], layout: String? = "tabs", noticeSeen: Bool = true) {
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        // "shell.tabs.noticeSeen" is TabBarNotice.seenKey; a UI test cannot see the app's own constant.
        app.launchArguments = ["-pairURL", pair, "-dev.openChat", ""]
            + (layout.map { ["-app.navigation", $0] } ?? [])
            + ["-shell.tabs.noticeSeen", noticeSeen ? "YES" : "NO"] + extra
        app.launchPinned(navigation: false)
    }

    @MainActor private func element(_ id: String) -> XCUIElement { app.descendants(matching: .any)[id].firstMatch }

    @MainActor private func shot(_ name: String) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        try? app.screenshot().pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent("tab-bar-\(name).png"))
    }

    @MainActor private func settle() { usleep(1_500_000) }

    /// The bar holds the places in the owner's order, each tab opens its own page, and the Assistant page keeps the bar
    /// under its composer (#27743): it is where the app opens, so the places stay in sight there.
    @MainActor func testThePlacesAreAlongTheFootAndEachOneOpens() {
        launch(["-tab", "dev"])
        XCTAssertTrue(app.waitSystemTabBar(true, timeout: 20), "no tab bar:\n\(app.debugDescription)")
        let bar = app.systemTabBar
        // The bar stands clear of the home indicator.
        let screen = app.frame
        XCTAssertLessThanOrEqual(bar.frame.maxY, screen.maxY - 20,
                                 "the bar runs into the home indicator: bar \(bar.frame), screen \(screen)")
        let assistant = app.systemTab(XCUIApplication.assistantTabNames)
        let agents = app.systemTab(XCUIApplication.agentsTabNames)
        let more = app.systemTab(XCUIApplication.moreTabNames)
        for (name, tab) in [("Assistant", assistant), ("Agents", agents), ("More", more)] {
            XCTAssertTrue(tab.exists, "\(name) is not on the bar: \(app.systemTabs.map(\.label))")
        }
        XCTAssertTrue(element("agents-top-bar").waitForExistence(timeout: 10), "Agents is not in front:\n\(app.debugDescription)")
        shot("agents")
        // Assistant first, then Agents, then More (the owner, 2026-12-08, #25980).
        let order = [assistant, agents, more].map(\.frame.minX)
        XCTAssertEqual(order, order.sorted(), "the places are out of order: \(order)")

        more.tap()
        settle()
        XCTAssertTrue(element("more-page").waitForExistence(timeout: 10), "More did not open:\n\(app.debugDescription)")
        let inbox = element("more-card-inbox")
        XCTAssertTrue(inbox.exists, "the Inbox card is not on the page:\n\(app.debugDescription)")
        shot("more")

        // The card's tap lands on its own page, not on a row of the place under More (which once opened an Agent's
        // chat), and the page it opens keeps the bar.
        // A touch at the card's own middle, not `inbox.tap()`: XCUI can read the card as not hittable; what has to
        // hold is where a finger lands, which is what this taps.
        inbox.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()
        settle()
        XCTAssertTrue(element("inbox.views").waitForExistence(timeout: 10),
                      "the Inbox card did not open the Inbox:\n\(app.debugDescription)")
        XCTAssertTrue(app.waitSystemTabBar(true), "a page opened from More lost the bar")
        shot("more-inbox")

        // The Assistant page: its composer over the bar, the bar still there, and no Assistant | Agents switch.
        assistant.tap()
        settle()
        let input = element("shell-composer-field")
        XCTAssertTrue(input.waitForExistence(timeout: 10), "no composer on the Assistant page:\n\(app.debugDescription)")
        XCTAssertTrue(app.waitSystemTabBar(true), "the Assistant page lost the bar:\n\(app.debugDescription)")
        XCTAssertLessThanOrEqual(input.frame.maxY, app.systemTabBar.frame.minY + 1,
                                 "the composer runs into the bar: composer \(input.frame), bar \(app.systemTabBar.frame)")
        XCTAssertFalse(app.buttons["shell-agents"].firstMatch.exists, "the Assistant | Agents switch is still there")
        shot("assistant")
    }

    /// Health opens inside More and keeps the bar, as every other card does (#24916). It used to be the one card that
    /// stepped out of More, because its home was only the Assistant page's `navigationDestination`.
    @MainActor func testTheHealthCardOpensInsideMoreAndKeepsTheBar() throws {
        launch(["-tab", "dev"])
        XCTAssertTrue(app.waitSystemTabBar(true, timeout: 20), "no tab bar:\n\(app.debugDescription)")
        app.systemTab(XCUIApplication.moreTabNames).tap()
        settle()
        XCTAssertTrue(element("more-page").waitForExistence(timeout: 10), "More did not open:\n\(app.debugDescription)")
        let health = element("more-card-health")
        try XCTSkipUnless(health.exists, "this build's navigation has no Health page")
        // A touch at the card's own middle, as the Inbox card above: XCUI reads the cards as not hittable.
        health.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()
        settle()
        // Pushed as a place inside More's own stack: a place's root carries ☰ in Back's seat (`ShellPlaceRoot`), which
        // the Assistant page's own pushed pages do not, so this says where the page landed and not only that one came.
        XCTAssertTrue(element("shell-place-sidebar").waitForExistence(timeout: 10),
                      "Health did not open as a place of More's stack:\n\(app.debugDescription)")
        XCTAssertTrue(app.waitSystemTabBar(true), "the card that opened Health lost the bar")
        shot("more-health")
    }

    /// The two cards of a row of More are one height and start at one top, whatever their symbol and whether they carry
    /// a count (#38461): a card was only as tall as its own symbol, so a row's shorter card ended above its neighbour.
    /// At the default size every card is one height (each of the mock's pages has a one-line title), so a count or a
    /// symbol never makes a card taller; at the interface's largest size (xxxLarge) a row still grows as one.
    /// PERSONA_SHOTS_APPEARANCE (light or dark) names the screenshots: the run sets the simulator's look
    /// (`simctl ui … appearance`) and the app follows it (`-ui.scheme system`, which keeps the icon and so brings no
    /// system alert over the shots).
    @MainActor func testTheCardsOfARowAreOneHeight() {
        // Every size is read and shot: a failure at the default size does not hide the largest one's.
        continueAfterFailure = true
        let appearance = ProcessInfo.processInfo.environment["PERSONA_SHOTS_APPEARANCE"] ?? "light"
        for size in ["L", "XXXL"] {
            app?.terminate()
            launch(["-tab", "dev", "-ui.scheme", "system"]
                   + (size == "L" ? [] : ["-UIPreferredContentSizeCategoryName", "UICTContentSizeCategory" + size]))
            XCTAssertTrue(app.waitSystemTabBar(true, timeout: 20), "no tab bar:\n\(app.debugDescription)")
            app.systemTab(XCUIApplication.moreTabNames).tap()
            settle()
            XCTAssertTrue(element("more-page").waitForExistence(timeout: 10), "More did not open:\n\(app.debugDescription)")
            shot("more-rows-\(size)-\(appearance)-top")
            let cards = moreCards()
            app.swipeUp()
            settle()
            shot("more-rows-\(size)-\(appearance)-bottom")

            guard cards.count >= 4 else {
                XCTFail("too few cards to have rows (\(size)): \(cards.map(\.id))")
                continue
            }
            let read = cards.map { "\($0.id) \($0.frame)" }.joined(separator: "\n")
            let rows = Dictionary(grouping: cards) { ($0.frame.minY * 2).rounded() / 2 }.values
            XCTAssertTrue(rows.allSatisfy { $0.count <= 2 } && rows.contains { $0.count == 2 },
                          "the cards are not in rows of two at one top (\(size)):\n\(read)")
            for row in rows {
                let heights = row.map(\.frame.height)
                XCTAssertLessThanOrEqual(heights.max()! - heights.min()!, 0.5, "a row's cards are not one height (\(size)):\n\(read)")
            }
            if size == "L" {
                let heights = cards.map(\.frame.height)
                XCTAssertLessThanOrEqual(heights.max()! - heights.min()!, 0.5,
                                         "a count or a symbol makes a card taller at the default size:\n\(read)")
            }
        }
    }

    /// More's cards, one each: its identifier without `more-card-` and its frame.
    @MainActor private func moreCards() -> [(id: String, frame: CGRect)] {
        let query = app.descendants(matching: .any).matching(NSPredicate(format: "identifier BEGINSWITH %@", "more-card-"))
        var seen = Set<String>()
        return query.allElementsBoundByIndex.compactMap { e in
            guard e.exists, seen.insert(e.identifier).inserted else { return nil }
            return (String(e.identifier.dropFirst("more-card-".count)), e.frame)
        }
    }

    /// The conversation's bar keeps New Chat alone on its right: Share conversation is the title menu's first item, and
    /// it opens the sharing sheet the bar's own button did (#29040).
    @MainActor func testShareIsTheTitleMenusFirstItem() {
        launch(["-tab", "assistant", "-openAssistant", "server/b2e4d6f8-0000-4000-8000-000000000001"])
        let title = element("persona-avatar")
        XCTAssertTrue(title.waitForExistence(timeout: 20), "no title on the conversation's bar:\n\(app.debugDescription)")
        XCTAssertTrue(element("assistant-new").waitForExistence(timeout: 5), "no New Chat on the bar:\n\(app.debugDescription)")
        XCTAssertFalse(element("assistant-top-share").exists, "the bar still has a Share button of its own")
        shot("conversation-bar")

        title.tap()
        // A menu item's identifier does not always reach XCUI: its label too.
        let share = app.buttons.matching(NSPredicate(format: "identifier == %@ OR label == %@", "assistant-share", "分享对话")).firstMatch
        XCTAssertTrue(share.waitForExistence(timeout: 5), "no Share conversation in the title menu:\n\(app.debugDescription)")
        let knowledge = app.buttons["知识库"].firstMatch
        XCTAssertTrue(knowledge.exists, "no Knowledge in the title menu:\n\(app.debugDescription)")
        XCTAssertLessThan(share.frame.minY, knowledge.frame.minY, "Share conversation is not above the menu's other items")
        shot("title-menu")

        share.tap()
        XCTAssertTrue(element("agentSharing.sheet").waitForExistence(timeout: 10),
                      "Share conversation opened no sharing sheet:\n\(app.debugDescription)")
    }

    /// The first screen says where the navigation went, and switching back leaves the phone on the old switch.
    @MainActor func testTheNoticeSwitchesBackToTheOldNavigation() {
        launch(["-tab", "assistant"], layout: nil, noticeSeen: false)
        let notice = element("tabs-notice")
        XCTAssertTrue(notice.waitForExistence(timeout: 20), "no notice on the first screen:\n\(app.debugDescription)")
        shot("notice")

        element("tabs-notice-back").tap()
        settle()
        XCTAssertFalse(app.systemTabBarShown, "the bar is still there after switching back:\n\(app.debugDescription)")
        XCTAssertTrue(app.buttons["shell-agents"].firstMatch.waitForExistence(timeout: 10),
                      "the old switch did not come back:\n\(app.debugDescription)")
        XCTAssertFalse(element("assistant-top-share").exists,
                       "the Assistant switch bar must not render a standalone Share button")
        shot("switched-back")
    }
}
