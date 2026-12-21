import XCTest

/// Verifies iOS `tasks-kernel` GA graduation (#31885):
/// - Core Tasks and Personal To-dos open directly on supporting hubs with no `tasks_kernel` Labs toggle.
/// - Single-home routing collapses to Core Tasks when `module.personal-todos` is off.
/// - Older hubs lacking `tasks_contracts_v1` show safe read-only upgrade guidance instead of the retired writable To-dos shell.
final class TasksKernelGAUITests: XCTestCase {
    override func setUpWithError() throws {
        continueAfterFailure = false
    }

    @MainActor private func call(_ hub: String, _ path: String) async throws -> Data {
        var request = URLRequest(url: try XCTUnwrap(URL(string: hub + path)))
        request.setValue("Bearer mock", forHTTPHeaderField: "Authorization")
        return try await URLSession.shared.data(for: request).0
    }

    @MainActor private func launch(_ hub: String, args: [String]) -> XCUIApplication {
        let app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-dev.openChat", ""] + args
        if let size = ProcessInfo.processInfo.environment["PERSONA_SHOTS_SIZE"] {
            app.launchArguments += ["-UIPreferredContentSizeCategoryName", size]
        }
        app.launchPinned()
        return app
    }

    @MainActor private func shot(_ app: XCUIApplication, _ name: String) throws {
        let env = ProcessInfo.processInfo.environment
        let image = app.screenshot()
        let attachment = XCTAttachment(screenshot: image)
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
        guard let dir = env["PERSONA_SHOTS"] else { return }
        let device = env["PERSONA_SHOTS_DEVICE"] ?? "iphone"
        let size = env["PERSONA_SHOTS_SIZE"].map { $0.contains("XXXL") ? "-xxxl" : "-" + $0 } ?? ""
        let appearance = env["PERSONA_SHOTS_APPEARANCE"] ?? "unknown"
        try image.pngRepresentation.write(to: URL(fileURLWithPath: "\(dir)/tasks-ga-\(device)-\(appearance)\(size)-\(name).png"))
    }

    private func element(_ app: XCUIApplication, _ id: String) -> XCUIElement {
        app.descendants(matching: .any)[id].firstMatch
    }

    @MainActor func testCoreTasksAndPersonalTodosDirectGAWithNoLabsToggle() async throws {
        let hub = try UITestHub.url("PERSONA_MOCK_HUB", flags: "MOCK_CORE_TASKS=1 MOCK_PERSONAL_TODOS=1")
        _ = try await call(hub, "/mock/reset")

        // 1. Core Tasks renders directly without any Labs switch.
        let coreApp = launch(hub, args: ["-tab", "assistant", "-openShellPage", "todos"])
        let firstRow = element(coreApp, "tasksKernel.core.row.todo_demo_stopped")
        XCTAssertTrue(firstRow.waitForExistence(timeout: 25), "missing Core Task row:\n\(coreApp.debugDescription)")
        XCTAssertTrue(coreApp.buttons["tasksKernel.core.toolbar.add"].waitForExistence(timeout: 10))
        try shot(coreApp, "core-tasks")
        coreApp.terminate()

        // 2. Personal To-dos renders when module.personal-todos is enabled.
        let personalApp = launch(hub, args: ["-tab", "assistant", "-openShellPage", "todos", "-openPersonalTodos", "YES"])
        let personalAdd = personalApp.buttons["tasksKernel.personal.toolbar.add"].firstMatch
        XCTAssertTrue(personalAdd.waitForExistence(timeout: 25), "missing Personal To-dos add button:\n\(personalApp.debugDescription)")
        let dentist = personalApp.staticTexts["Dentist appointment"].firstMatch
        XCTAssertTrue(dentist.waitForExistence(timeout: 15), "missing Personal To-do row:\n\(personalApp.debugDescription)")
        try shot(personalApp, "personal-todos")
        personalApp.terminate()

        // 3. Settings > Labs no longer exposes tasks_kernel toggle.
        let labsApp = launch(hub, args: ["-tab", "settings", "-openLabsSettings", "YES"])
        XCTAssertTrue(labsApp.switches["settings.labs.agentsHighlights"].waitForExistence(timeout: 25), "missing Labs toggle:\n\(labsApp.debugDescription)")
        XCTAssertFalse(element(labsApp, "settings.labs.tasksKernel").exists, "retired tasks_kernel toggle must not appear in Labs")
        try shot(labsApp, "labs")
    }

    @MainActor func testSingleHomeCoreTasksWhenPersonalTodosOff() async throws {
        let hub = try UITestHub.url("PERSONA_SINGLE_HOME_HUB", flags: "MOCK_CORE_TASKS=1 MOCK_PERSONAL_TODOS=off")
        _ = try await call(hub, "/mock/reset")

        let app = launch(hub, args: ["-tab", "assistant", "-openShellPage", "todos", "-openPersonalTodos", "YES"])
        let firstRow = element(app, "tasksKernel.core.row.todo_demo_stopped")
        XCTAssertTrue(firstRow.waitForExistence(timeout: 25), "expected single-home Core Tasks row:\n\(app.debugDescription)")
        XCTAssertFalse(element(app, "tasksKernel.personal.starting").exists)
        XCTAssertFalse(app.buttons["tasksKernel.personal.toolbar.add"].exists)
        try shot(app, "single-home")
    }

    @MainActor func testOlderHubShowsReadOnlyUpgradeGuidance() async throws {
        // The plain mock: no MOCK_CORE_TASKS, so the hub lacks tasks_contracts_v1 like an older one.
        let hub = try UITestHub.url("PERSONA_LEGACY_HUB")
        _ = try await call(hub, "/mock/reset")

        let app = launch(hub, args: ["-tab", "assistant", "-openShellPage", "todos"])
        let upgradeNotice = element(app, "tasksKernel.core.upgradeRequired")
        XCTAssertTrue(upgradeNotice.waitForExistence(timeout: 25), "expected read-only upgrade notice:\n\(app.debugDescription)")
        XCTAssertFalse(app.buttons["todos.filter"].exists, "legacy writable To-dos shell must not render")
        XCTAssertFalse(app.buttons["tasksKernel.core.toolbar.add"].exists, "write controls must stay hidden on older hubs")
        try shot(app, "upgrade-required")
    }
}
