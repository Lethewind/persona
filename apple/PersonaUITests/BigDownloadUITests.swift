import XCTest

// Large downloads show real progress and go on from where they stopped, Save to Files ones after the app is killed too
// (#37542, docs/apple/ios.md「Large downloads」),
// against scripts/mock/mock_hub.py with MOCK_BIG_DOWNLOAD=gen:48 (PERSONA_MOCK_HUB), or with real videos of hundreds of
// MB (MOCK_BIG_DOWNLOAD=<video>,<another>) for the end-to-end runs. Each test taps its own of the chat's eight video
// cards, so none finds another's copy. The mock's GET /mock/bigdl slows a download down, cuts it, refuses connections
// for a while (a hub restarting) and changes the file; its log says what each answer sent. Each test prints a line
// `BIGDL <test> ms=… sent=… size=… answers=… …` with what it measured. PERSONA_SHOTS saves screenshots there too.
final class BigDownloadUITests: XCTestCase {
    private let widget = "a1f3c2d4-0000-4000-8000-000000000001"
    /// The system player opened on the downloaded video (`finish`): a real video is whole and plays.
    private var played = false

    /// When each test starts and ends, for what an end-to-end run measures beside it (memory, the files kept).
    override func setUp() {
        super.setUp()
        print("BIGDL-START \(name) at=\(Date.now.timeIntervalSince1970)")
    }

    override func tearDown() {
        print("BIGDL-END \(name) at=\(Date.now.timeIntervalSince1970)")
        super.tearDown()
    }

    private var hub: String {
        get throws { try UITestHub.url(flags: "MOCK_BIG_DOWNLOAD=gen:48") }
    }

    /// The mock's state after `query` (rate=, cut=, change=1, down=, reset=1).
    private struct Mock: Decodable {
        struct Read: Decodable {
            var path: String
            var range: String?
            var status: Int
            var start: Int
            var sent: Int
            var dropped: Bool
        }

        var path: String
        var size: Int
        var etag: String
        var reads: [Read]
    }

    private final class Answer: @unchecked Sendable {
        var data: Data?
    }

    private func mock(_ query: String = "") throws -> Mock {
        let url = URL(string: try hub + "/mock/bigdl" + (query.isEmpty ? "" : "?" + query))!
        let done = DispatchSemaphore(value: 0)
        let answer = Answer()
        URLSession.shared.dataTask(with: url) { data, _, _ in
            answer.data = data
            done.signal()
        }.resume()
        _ = done.wait(timeout: .now() + 10)
        return try JSONDecoder().decode(Mock.self, from: try XCTUnwrap(answer.data, "the mock did not answer \(url)"))
    }

    private func launch() throws -> XCUIApplication {
        continueAfterFailure = false
        let app = XCUIApplication()
        let pair = "persona://pair?url=" + (try hub).addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-openSession", "macbook/" + widget, "-openAgentsFresh", "YES", "-openChatsFresh", "YES"]
        app.launchPinned()
        return app
    }

    /// Card `n` of the chat's eight, scrolled into view.
    @MainActor private func card(_ app: XCUIApplication, _ n: Int) -> XCUIElement {
        let card = app.buttons.matching(NSPredicate(format: "identifier == %@ AND label ENDSWITH %@", "video-card", " \(n).mp4")).firstMatch
        // The message shows its first three files; Show All unfolds the rest.
        let more = app.buttons["file-cards-more"].firstMatch
        _ = app.buttons["video-card"].firstMatch.waitForExistence(timeout: 30)
        if !card.exists, more.exists { more.tap() }
        XCTAssertTrue(card.waitForExistence(timeout: 30), "no card \(n):\n\(app.debugDescription)")
        for _ in 0..<8 where !card.isHittable {
            let window = app.windows.firstMatch
            let top = card.frame.minY < window.frame.midY
            window.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: top ? 0.35 : 0.65))
                .press(forDuration: 0.05, thenDragTo: window.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: top ? 0.65 : 0.35)))
        }
        XCTAssertTrue(card.isHittable, "card \(n) is not on screen:\n\(app.debugDescription)")
        return card
    }

    private static func percent(_ text: String) -> Int? {
        guard let match = text.firstMatch(of: #/(\d+)%/#) else { return nil }
        return Int(match.1)
    }

    private func status(_ card: XCUIElement) -> String { card.value as? String ?? "" }

    /// The card's text every `every` seconds until `until` holds or `limit` passes; the texts seen.
    @MainActor private func watch(_ card: XCUIElement, every: TimeInterval = 0.3, limit: TimeInterval,
                                  until: (String) -> Bool) -> [(TimeInterval, String)] {
        let start = Date.now
        var seen: [(TimeInterval, String)] = []
        while Date.now.timeIntervalSince(start) < limit {
            // The system player over the chat once a video is whole: the card is out of reach, the download is over.
            guard card.exists else {
                seen.append((Date.now.timeIntervalSince(start), "(covered)"))
                break
            }
            let text = status(card)
            if seen.last?.1 != text { seen.append((Date.now.timeIntervalSince(start), text)) }
            if until(text) { break }
            Thread.sleep(forTimeInterval: every)
        }
        return seen
    }

    private func downloading(_ text: String) -> Bool { text.contains("正在下载") || text.contains("Downloading") }

    /// Waits for the download to end (the card shows the video's details again) and dismisses whatever it opened: the
    /// system player for a video, the toast for made-up bytes that do not play.
    @MainActor private func finish(_ app: XCUIApplication, _ card: XCUIElement, limit: TimeInterval) -> [(TimeInterval, String)] {
        _ = watch(card, every: 0.1, limit: 5) { downloading($0) } // the tap's download has begun (the card says so)
        let seen = watch(card, limit: limit) { !downloading($0) }
        print("BIGDL-DONE \(name) at=\(Date.now.timeIntervalSince1970)") // what comes after is the player, not the download
        let close = app.buttons.matching(NSPredicate(format: "label IN %@", ["关闭", "Close", "完成", "Done"])).firstMatch
        if close.waitForExistence(timeout: 5) {
            played = true
            let at = close.frame
            for _ in 0..<4 where close.exists {
                app.coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: at.midX, dy: at.midY)).tap()
                Thread.sleep(forTimeInterval: 1)
            }
        }
        XCTAssertTrue(card.waitForExistence(timeout: 10), "the card did not come back after the player")
        XCTAssertFalse(downloading(status(card)), "still downloading after \(Int(limit)) s: \(seen.suffix(3))")
        return seen
    }

    @MainActor private func shot(_ app: XCUIApplication, _ name: String) {
        let png = app.screenshot()
        let attachment = XCTAttachment(screenshot: png)
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
        if let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] {
            try? png.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent(name + ".png"))
        }
    }

    /// The answers for card `n` after `from` answers, checked to add up to one file with nothing sent twice.
    private func answers(_ n: Int, after from: Int = 0) throws -> [Mock.Read] {
        try mock().reads.dropFirst(from).filter { $0.path.hasPrefix("/tmp/bigdl/\(n)/") }
    }

    private func report(_ name: String, ms: Int, _ reads: [Mock.Read], size: Int, _ extra: String = "") {
        let ranges = reads.map { "\($0.status):\($0.start)+\($0.sent)\($0.dropped ? "x" : "")" }.joined(separator: ",")
        print("BIGDL \(name) ms=\(ms) sent=\(reads.reduce(0) { $0 + $1.sent }) size=\(size) answers=\(reads.count) "
              + "again=\(again(reads)) played=\(played) [\(ranges)] \(extra)")
    }

    /// Bytes sent more than once: a dropped answer's count is what the mock wrote, and what was still on its way when
    /// the connection went (a killed app, a restart) is asked for again.
    private func again(_ reads: [Mock.Read]) -> Int {
        var have = 0, again = 0
        for read in reads where read.sent > 0 || read.status == 206 {
            if read.status == 200 { have = 0 } else { again += max(0, have - read.start) }
            have = (read.status == 200 ? 0 : read.start) + read.sent
        }
        return again
    }

    /// Checks the answers make one file: a 206 starts within the bytes so far (never past them: no hole), a 200 starts
    /// over, and the last one ends at the file's end; bytes asked for again stay a small part of the file.
    private func assertJoined(_ reads: [Mock.Read], size: Int, file: StaticString = #filePath, line: UInt = #line) {
        var have = 0
        for read in reads where read.sent > 0 || read.status == 206 {
            if read.status == 206 {
                XCTAssertLessThanOrEqual(read.start, have, "a hole before an answer: \(reads)", file: file, line: line)
            }
            have = (read.status == 200 ? 0 : read.start) + read.sent
        }
        XCTAssertEqual(have, size, "the bytes do not end at the file's end: \(reads)", file: file, line: line)
        XCTAssertLessThanOrEqual(again(reads), max(size / 10, 8 << 20), "too much downloaded twice: \(reads)", file: file, line: line)
    }

    private func rate(_ size: Int, seconds: Int) -> Int { max(size / seconds, 1 << 20) }

    // MARK: - Scenarios

    /// Progress moves as the bytes come, never back, and ends with the whole file in one answer.
    @MainActor func testProgressMovesAndEndsAtTheWholeFile() throws {
        let size = try mock("reset=1").size
        _ = try mock("rate=\(rate(size, seconds: 12))")
        let app = try launch()
        let card = card(app, 1)
        let start = Date.now
        card.tap()
        let seen = finish(app, card, limit: 600)
        let ms = Int(Date.now.timeIntervalSince(start) * 1000)
        let percents = seen.compactMap { downloading($0.1) ? Self.percent($0.1) : nil }
        XCTAssertGreaterThanOrEqual(Set(percents.filter { $0 > 0 && $0 < 100 }).count, 4, "progress did not move on the way: \(seen)")
        XCTAssertEqual(percents, percents.sorted(), "progress went back: \(percents)")
        let reads = try answers(1)
        XCTAssertEqual(reads.count, 1, "\(reads)")
        assertJoined(reads, size: size)
        report("normal", ms: ms, reads, size: size, "percents=\(percents.count)")
    }

    /// A connection cut midway: the app asks for the rest by itself, nothing is sent twice.
    @MainActor func testACutConnectionGoesOnByItself() throws {
        let size = try mock("reset=1").size
        _ = try mock("rate=\(rate(size, seconds: 12))&cut=\(size * 2 / 5)")
        let app = try launch()
        let card = card(app, 2)
        let start = Date.now
        card.tap()
        let seen = finish(app, card, limit: 600)
        let reads = try answers(2)
        XCTAssertEqual(reads.first?.dropped, true, "\(reads)")
        XCTAssertEqual(reads.last?.status, 206, "\(reads)")
        assertJoined(reads, size: size)
        let percents = seen.compactMap { downloading($0.1) ? Self.percent($0.1) : nil }
        XCTAssertEqual(percents, percents.sorted(), "progress went back over the cut: \(percents)")
        report("cut", ms: Int(Date.now.timeIntervalSince(start) * 1000), reads, size: size, "kept=\(reads.first?.sent ?? 0)")
    }

    /// The hub restarts midway (answers dropped, connections refused for a few seconds): the app goes on by itself.
    @MainActor func testAHubRestartingMidwayGoesOnByItself() throws {
        let size = try mock("reset=1").size
        _ = try mock("rate=\(rate(size, seconds: 15))")
        let app = try launch()
        let card = card(app, 3)
        let start = Date.now
        card.tap()
        _ = watch(card, limit: 120) { (Self.percent($0) ?? 0) >= 30 }
        _ = try mock("down=6")
        let seen = finish(app, card, limit: 600)
        let reads = try answers(3)
        XCTAssertTrue(reads.contains { $0.dropped }, "\(reads)")
        assertJoined(reads, size: size)
        let percents = seen.compactMap { downloading($0.1) ? Self.percent($0.1) : nil }
        XCTAssertEqual(percents, percents.sorted(), "\(percents)")
        report("hub-restart", ms: Int(Date.now.timeIntervalSince(start) * 1000), reads, size: size)
    }

    /// The hub is away longer than the app tries: the card says how far it got, and a tap later goes on from there.
    @MainActor func testALongOutageStopsWithHowFarItGotAndATapGoesOn() throws {
        let size = try mock("reset=1").size
        _ = try mock("rate=\(rate(size, seconds: 15))")
        let app = try launch()
        let card = card(app, 4)
        let start = Date.now
        card.tap()
        _ = watch(card, limit: 120) { (Self.percent($0) ?? 0) >= 30 }
        _ = try mock("down=40")
        let down = Date.now
        let paused = watch(card, limit: 60) { $0.contains("已下载") || $0.contains("downloaded") }
        XCTAssertTrue(status(card).contains("已下载") || status(card).contains("downloaded"), "no paused state: \(paused)")
        shot(app, "bigdl-paused")
        let kept = Self.percent(status(card)) ?? 0
        XCTAssertGreaterThanOrEqual(kept, 30)
        Thread.sleep(forTimeInterval: max(0, 41 - Date.now.timeIntervalSince(down)))
        card.tap()
        let seen = finish(app, card, limit: 600)
        let first = seen.compactMap { downloading($0.1) ? Self.percent($0.1) : nil }.first ?? 0
        XCTAssertGreaterThanOrEqual(first, kept, "the tap started over: \(seen.prefix(3))")
        let reads = try answers(4)
        assertJoined(reads, size: size)
        report("long-outage", ms: Int(Date.now.timeIntervalSince(start) * 1000), reads, size: size, "paused_at=\(kept)%")
    }

    /// The app goes to the background midway and comes back: the download goes on (by itself, from the kept bytes).
    @MainActor func testTheAppInTheBackgroundGoesOnWhenBack() throws {
        let size = try mock("reset=1").size
        _ = try mock("rate=\(rate(size, seconds: 60))") // longer than the half minute iOS gives in the background
        let app = try launch()
        let card = card(app, 5)
        let start = Date.now
        card.tap()
        _ = watch(card, limit: 120) { (Self.percent($0) ?? 0) >= 20 }
        XCUIDevice.shared.press(.home)
        Thread.sleep(forTimeInterval: 45)
        app.activate()
        _ = finish(app, card, limit: 600)
        let reads = try answers(5)
        assertJoined(reads, size: size)
        report("background", ms: Int(Date.now.timeIntervalSince(start) * 1000), reads, size: size)
    }

    /// The app is killed midway: opened again, the card says how far it got, and a tap goes on from there.
    @MainActor func testAKilledAppGoesOnFromTheKeptBytes() throws {
        let size = try mock("reset=1").size
        _ = try mock("rate=\(rate(size, seconds: 15))")
        var app = try launch()
        var card = card(app, 6)
        let start = Date.now
        card.tap()
        _ = watch(card, limit: 120) { (Self.percent($0) ?? 0) >= 30 }
        app.terminate()
        app = try launch()
        card = self.card(app, 6)
        let kept = watch(card, limit: 20) { $0.contains("已下载") || $0.contains("downloaded") }
        XCTAssertTrue(status(card).contains("已下载") || status(card).contains("downloaded"), "no kept state after a relaunch: \(kept)")
        shot(app, "bigdl-relaunched")
        let keptPercent = Self.percent(status(card)) ?? 0
        card.tap()
        _ = finish(app, card, limit: 600)
        let reads = try answers(6)
        XCTAssertEqual(reads.last?.status, 206, "\(reads)")
        assertJoined(reads, size: size)
        report("killed", ms: Int(Date.now.timeIntervalSince(start) * 1000), reads, size: size, "kept=\(keptPercent)%")
    }

    /// On a slow network the card's numbers keep changing, not standing still for seconds.
    @MainActor func testASlowNetworkStillMovesSmoothly() throws {
        let size = try mock("reset=1").size
        _ = try mock("rate=\(1 << 20)")
        let app = try launch()
        let card = card(app, 7)
        let start = Date.now
        card.tap()
        let seen = watch(card, every: 0.2, limit: 10) { _ in false }
        let gaps = zip(seen, seen.dropFirst()).map { $1.0 - $0.0 }
        XCTAssertGreaterThanOrEqual(seen.count, 8, "the card's text changed only \(seen.count) times in 10 s: \(seen)")
        XCTAssertLessThan(gaps.max() ?? 0, 2, "the text stood still for \(gaps.max() ?? 0) s: \(seen)")
        _ = try mock("rate=0")
        _ = finish(app, card, limit: 600)
        let reads = try answers(7)
        assertJoined(reads, size: size)
        report("slow", ms: Int(Date.now.timeIntervalSince(start) * 1000), reads, size: size,
               String(format: "changes=%d max_gap=%.1fs", seen.count, gaps.max() ?? 0))
    }

    /// The card while it downloads and after a second tap stops it (PERSONA_SHOTS: bigdl-card-downloading,
    /// bigdl-card-stopped), for the screen's review in light and dark. Card 9: the scenarios have 1 to 8.
    @MainActor func testCardShots() throws {
        let size = try mock("reset=1").size
        _ = try mock("rate=\(max(size / 40, 1 << 20))")
        let app = try launch()
        let card = card(app, 9)
        card.tap()
        _ = watch(card, limit: 30) { (Self.percent($0) ?? 0) >= 20 }
        shot(app, "bigdl-card-downloading")
        card.tap()
        let stopped = watch(card, limit: 10) { !self.downloading($0) }
        Thread.sleep(forTimeInterval: 1) // the text's change has faded in
        shot(app, "bigdl-card-stopped")
        XCTAssertTrue(status(card).contains("已下载") || status(card).contains("downloaded"), "no stopped state: \(stopped)")
    }

    /// Save to Files on the Files page and the app killed midway (#37542, the queue that outlives the app): opened
    /// again, the download goes on by itself from the bytes it kept, and Save to Files opens once the file is whole.
    @MainActor func testSaveToFilesGoesOnAfterTheAppIsKilled() throws {
        let first = try mock("reset=1")
        _ = try mock("rate=\(rate(first.size, seconds: 20))")
        let name = (first.path as NSString).lastPathComponent
        var app = try saveToFiles(name)
        let start = Date.now
        Thread.sleep(forTimeInterval: 6) // about 30 %
        shot(app, "bigdl-save-row")
        app.terminate()

        app = try launch()
        let going = app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@ OR label CONTAINS %@", "继续下载", "Continuing")).firstMatch
        XCTAssertTrue(going.waitForExistence(timeout: 60), "the download did not go on by itself:\n\(app.debugDescription)")
        shot(app, "bigdl-save-continuing")
        let reads = try finished(name, limit: 180)
        // Save to Files runs in another process: its buttons are not in this app's tree, but it covers the chat.
        let chat = app.buttons["video-card"].firstMatch
        XCTAssertTrue(chat.waitForExistence(timeout: 30))
        let covered = expectation(for: NSPredicate(format: "hittable == false"), evaluatedWith: chat)
        wait(for: [covered], timeout: 60)
        Thread.sleep(forTimeInterval: 2)
        shot(app, "bigdl-save-picker")
        XCTAssertEqual(reads.first?.dropped, true, "\(reads)")
        XCTAssertEqual(reads.last?.status, 206, "it started over instead of going on: \(reads)")
        assertJoined(reads, size: first.size)
        report("save-killed", ms: Int(Date.now.timeIntervalSince(start) * 1000), reads, size: first.size)
    }

    /// Save to Files on the Files page while the hub is away longer than the app tries: the row stays and says how far
    /// it got, and a tap on it goes on from there, into Save to Files. Its own name in ~/Movies (another-…).
    @MainActor func testAStoppedSaveToFilesGoesOnWhenItsRowIsTapped() throws {
        let first = try mock("reset=1")
        _ = try mock("rate=\(rate(first.size, seconds: 20))")
        let name = "another-" + (first.path as NSString).lastPathComponent
        let app = try saveToFiles(name)
        let start = Date.now
        Thread.sleep(forTimeInterval: 6)
        _ = try mock("down=40")
        let down = Date.now
        // To VoiceOver the stopped row is one button: the file's name and how far it got (#38252).
        let row = app.buttons.matching(NSPredicate(format: "label CONTAINS %@ AND (label CONTAINS %@ OR label CONTAINS %@)",
                                                   name, "轻点继续", "Tap to resume")).firstMatch
        XCTAssertTrue(row.waitForExistence(timeout: 60), "no stopped row that is a button with its name and status:\n\(app.debugDescription)")
        XCTAssertTrue(row.label.contains("已下载") || row.label.contains("downloaded"), row.label)
        Thread.sleep(forTimeInterval: 1)
        shot(app, "bigdl-save-stopped")
        Thread.sleep(forTimeInterval: max(0, 41 - Date.now.timeIntervalSince(down)))
        row.tap()
        let reads = try finished(name, limit: 180)
        XCTAssertEqual(reads.last?.status, 206, "the tap started over: \(reads)")
        assertJoined(reads, size: first.size)
        report("save-stopped", ms: Int(Date.now.timeIntervalSince(start) * 1000), reads, size: first.size)
    }

    /// The mock's answers for ~/Movies/<name>, once one of them went to the end of the file (or after `limit`).
    private func finished(_ name: String, limit: TimeInterval) throws -> [Mock.Read] {
        let deadline = Date.now.addingTimeInterval(limit)
        while true {
            let reads = try mock().reads.filter { $0.path.hasSuffix("/Movies/" + name) }
            if reads.contains(where: { !$0.dropped && $0.sent > 0 }) || Date.now > deadline { return reads }
            Thread.sleep(forTimeInterval: 1)
        }
    }

    /// The machine page's Files, ~/Movies, the file's long press › Save to Files: the download starts.
    @MainActor private func saveToFiles(_ name: String) throws -> XCUIApplication {
        continueAfterFailure = false
        let app = XCUIApplication()
        let pair = "persona://pair?url=" + (try hub).addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-tab", "settings", "-openMachines", "YES", "-openMachineDetail", "macbook"]
        app.launchPinned()
        let files = app.buttons["machine.files"]
        XCTAssertTrue(files.waitForExistence(timeout: 40), "no Files row on the machine page")
        for _ in 0..<6 where !files.isHittable { app.swipeUp(velocity: .slow) }
        files.tap()
        let folder = app.staticTexts["Movies"]
        XCTAssertTrue(folder.waitForExistence(timeout: 20), "no Movies folder:\n\(app.debugDescription)")
        folder.tap()
        let file = app.staticTexts[name]
        XCTAssertTrue(file.waitForExistence(timeout: 20), "no \(name) in Movies:\n\(app.debugDescription)")
        file.press(forDuration: 1.2)
        let save = app.buttons["存到「文件」"]
        XCTAssertTrue(save.waitForExistence(timeout: 5), "no Save to Files in the menu")
        save.tap()
        return app
    }

    /// The file changes on the computer midway: the app downloads the new one whole, never joining the two.
    @MainActor func testAChangedFileIsDownloadedAgainNotJoined() throws {
        let first = try mock("reset=1")
        _ = try mock("rate=\(rate(first.size, seconds: 15))")
        let app = try launch()
        let card = card(app, 8)
        let start = Date.now
        card.tap()
        _ = watch(card, limit: 120) { (Self.percent($0) ?? 0) >= 30 }
        let changed = try mock("change=1&down=1")
        XCTAssertNotEqual(changed.etag, first.etag, "the mock has one file only: give MOCK_BIG_DOWNLOAD two")
        _ = finish(app, card, limit: 600)
        let reads = try answers(8)
        let last = try XCTUnwrap(reads.last)
        XCTAssertEqual(last.status, 200, "the new file must come whole: \(reads)")
        XCTAssertNotNil(last.range, "the app asked for the rest with If-Range: \(reads)")
        assertJoined(reads, size: changed.size)
        report("changed", ms: Int(Date.now.timeIntervalSince(start) * 1000), reads, size: changed.size)
    }
}
