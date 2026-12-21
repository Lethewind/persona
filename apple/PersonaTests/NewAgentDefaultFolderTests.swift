import Foundation
import PersonaWire
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Regression tests for New Agent default folder fallback and disabled-start reasons on Apple clients (#21342, Refs #21299).
@MainActor
@Suite(.serialized)
struct NewAgentDefaultFolderTests {
    private struct RenderedElement {
        var id: String
        var label: String
        var button: Bool
        var enabled: Bool
    }

    private func decodeMachine(id: String, name: String, online: Bool = true, home: String? = nil) throws -> Machine {
        let homeJSON = home.map { #","home":"\#($0)""# } ?? ""
        return try JSON.decoder.decode(Machine.self, from: Data("""
        {"id":"\(id)","name":"\(name)","kind":"local","online":\(online)\(homeJSON)}
        """.utf8))
    }

    private func decodeSession(
        machineID: String = "fresh",
        sessionID: String,
        cwd: String,
        assistant: Bool = false,
        archived: Bool? = nil,
        updatedAt: String? = nil,
        stateSince: String? = nil,
        startedAt: String? = nil,
        group: String = ""
    ) throws -> Session {
        var fields: [String] = [
            #""machine_id":"\#(machineID)""#,
            #""session_id":"\#(sessionID)""#,
            #""title":"Session \#(sessionID)""#,
            #""cwd":"\#(cwd.replacingOccurrences(of: "\\", with: "\\\\"))""#,
            #""status":"idle""#,
            #""state":"idle""#,
            #""assistant":\#(assistant)"#,
        ]
        if let archived { fields.append(#""archived":\#(archived)"#) }
        if let updatedAt { fields.append(#""updated_at":"\#(updatedAt)""#) }
        if let stateSince { fields.append(#""state_since":"\#(stateSince)""#) }
        if let startedAt { fields.append(#""started_at":"\#(startedAt)""#) }
        var session = try JSON.decoder.decode(Session.self, from: Data("{\(fields.joined(separator: ","))}".utf8))
        session.group = group
        return session
    }

    private func readyInput(
        hasMachine: Bool = true,
        machineOnline: Bool = true,
        hasPreset: Bool = false,
        hasMachinesShown: Bool = true,
        hasOnlineMachine: Bool = true,
        defaultsLoaded: Bool = true,
        loading: Bool = false,
        starting: Bool = false,
        presetNeedsModels: Bool = false,
        cwd: String = "/home/alice",
        desktopScratch: Bool = false,
        launcher: String = "claude",
        unifiedModels: Bool = false,
        hasLaunchers: Bool = true,
        codexNeedsMessage: Bool = false,
        orchestratorProblem: String? = nil,
        attachmentsHold: String? = nil
    ) -> NewAgentStart.ReadinessInput {
        NewAgentStart.ReadinessInput(
            hasMachine: hasMachine,
            machineOnline: machineOnline,
            hasPreset: hasPreset,
            hasMachinesShown: hasMachinesShown,
            hasOnlineMachine: hasOnlineMachine,
            defaultsLoaded: defaultsLoaded,
            loading: loading,
            starting: starting,
            presetNeedsModels: presetNeedsModels,
            cwd: cwd,
            desktopScratch: desktopScratch,
            launcher: launcher,
            unifiedModels: unifiedModels,
            hasLaunchers: hasLaunchers,
            codexNeedsMessage: codexNeedsMessage,
            orchestratorProblem: orchestratorProblem,
            attachmentsHold: attachmentsHold
        )
    }

    private func renderNewChat(
        machine: Machine,
        dirsJSON: String,
        launchersJSON: String = #"{"launchers":[{"name":"claude"}]}"#,
        sessions: [Session] = [],
        savedCwd: String? = nil,
        statJSON: String? = nil,
        refuseStart: Bool = false,
        appearance: ColorScheme = .light,
        shotName: String? = nil
    ) async throws -> [RenderedElement] {
        try automation(true)
        defer { try? automation(false) }

        let defaults = UserDefaults.standard
        let keys = [
            "newChat.machine",
            "cwd.\(machine.id)",
            "launcher.\(machine.id)",
            "mode.\(machine.id)",
            "effort.\(machine.id)",
        ]
        let previous = Dictionary(uniqueKeysWithValues: keys.map { ($0, defaults.object(forKey: $0)) })
        defer {
            for key in keys {
                if let value = previous[key] ?? nil {
                    defaults.set(value, forKey: key)
                } else {
                    defaults.removeObject(forKey: key)
                }
            }
        }
        for key in keys { defaults.removeObject(forKey: key) }
        defaults.set(machine.id, forKey: "newChat.machine")
        if let savedCwd {
            defaults.set(savedCwd, forKey: "cwd.\(machine.id)")
        }

        let hub = FakeHub()
        hub.on("GET", "/api/v1/machines/\(machine.id)/launchers", json: launchersJSON)
        hub.on("GET", "/api/v1/machines/\(machine.id)/dirs", json: dirsJSON)
        if let statJSON { hub.on("GET", "/api/v1/machines/\(machine.id)/stat", json: statJSON) }
        hub.on("GET", "/api/v1/workspaces", json: #"{"workspaces":[]}"#)

        if refuseStart {
            hub.on("POST", "/api/v1/sessions") { _ in
                throw APIError(status: 400, message: "Choose another folder",
                               fields: ["code": "directory_missing", "delivered": "none"])
            }
        }

        let stateDir = FileManager.default.temporaryDirectory.appending(path: "new-agent-default-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: stateDir) }
        let model = AppModel(stateFolder: stateDir)
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.replaceMachines("", [machine])
        if !sessions.isEmpty {
            model.applySessions([machine.ref: sessions])
        }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        let root = NewChatView(initialPrompt: refuseStart ? "Review the release notes" : "") { _ in }
            .environment(model)
            .environment(\.colorScheme, appearance)
        window.rootViewController = UIHostingController(rootView: root)
        window.overrideUserInterfaceStyle = appearance == .dark ? .dark : .light
        window.backgroundColor = .systemBackground
        window.isHidden = false
        window.layoutIfNeeded()
        defer { window.isHidden = true }

        let startTitle = String(localized: "Start Chat")
        var elements = windowElements(in: window)
        for _ in 0..<50 {
            let loaded = !machine.online
                || (!hub.sent("GET", "/api/v1/machines/\(machine.id)/dirs").isEmpty
                    && !hub.sent("GET", "/api/v1/machines/\(machine.id)/launchers").isEmpty)
            let hasStart = elements.contains { $0.traits.contains(.button) && $0.label == startTitle }
            let hasDirectory = elements.contains { $0.id == "newChat.directory" }
            if loaded && hasStart && hasDirectory {
                // Allow SwiftUI one settle cycle after loadMachine publishes state.
                try await Task.sleep(for: .milliseconds(150))
                window.layoutIfNeeded()
                elements = windowElements(in: window)
                break
            }
            try await Task.sleep(for: .milliseconds(100))
            window.layoutIfNeeded()
            elements = windowElements(in: window)
        }
        if refuseStart {
            let start = try #require(elements.first { $0.traits.contains(.button) && $0.label == startTitle })
            try #require(start.object.accessibilityActivate())
            for _ in 0..<40 {
                try await Task.sleep(for: .milliseconds(50))
                window.layoutIfNeeded()
                elements = windowElements(in: window)
                if elements.contains(where: { $0.id == "newChat.error" }) { break }
            }
            #expect(hub.sent("POST", "/api/v1/sessions").count == 1)
            #expect(defaults.string(forKey: "cwd.\(machine.id)") == nil)
            if let shotName { shot(window, shotName) }
            // Read the request after a real second tap. The first-message
            // field can be below the fold on a smaller iPhone.
            let alternate = try #require(elements.first { $0.traits.contains(.button) && $0.label.contains("recovered") })
            try #require(alternate.object.accessibilityActivate())
            try await Task.sleep(for: .milliseconds(150))
            window.layoutIfNeeded()
            let retry = try #require(windowElements(in: window).first { $0.traits.contains(.button) && $0.label == startTitle })
            hub.on("POST", "/api/v1/sessions", json: #"{"session":{"machine_id":"removed","session_id":"new","title":"Started","cwd":"/work/recovered","status":"idle","state":"idle"}}"#)
            try #require(retry.object.accessibilityActivate())
            for _ in 0..<40 {
                try await Task.sleep(for: .milliseconds(50))
                if hub.sent("POST", "/api/v1/sessions").count == 2 { break }
            }
            let requests = hub.sent("POST", "/api/v1/sessions")
            try #require(requests.count == 2)
            let body = try #require(requests.last?.body)
            let sent = try #require(JSONSerialization.jsonObject(with: body) as? [String: Any])
            #expect(sent["cwd"] as? String == "/work/recovered")
            #expect(sent["name_hint"] as? String == "Review the release notes")
        }
        if !refuseStart, let shotName {
            shot(window, shotName)
        }
        return elements.map {
            RenderedElement(
                id: $0.id,
                label: $0.label,
                button: $0.traits.contains(.button),
                enabled: !$0.traits.contains(.notEnabled)
            )
        }
    }

    private func windowElements(in window: UIWindow) -> [RuntimeCLI.Element] {
        RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
    }

    private func shot(_ window: UIWindow, _ name: String) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        let image = UIGraphicsImageRenderer(bounds: window.bounds).image { _ in
            window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
        }
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        try? image.pngData()?.write(to: URL(fileURLWithPath: dir + "/\(name).png"))
    }

    private func automation(_ on: Bool) throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        let set = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: Enable.self)(on ? 1 : 0)
    }

    // MARK: - Rendered NewChatView regression tests (failed before fix, pass after)

    @Test func deletedAfterOpeningKeepsTheDraftAndRequiresAnotherFolder() async throws {
        let machine = try decodeMachine(id: "removed", name: "Work Mac", home: "/home/alice")
        let elements = try await renderNewChat(
            machine: machine,
            dirsJSON: #"{"path":"/home/alice","entries":[],"recent":[{"path":"/work/old","name":"old"},{"path":"/work/recovered","name":"recovered"}]}"#,
            savedCwd: "/work/old", refuseStart: true, shotName: "missing-at-dispatch"
        )
        #expect(elements.contains { $0.id == "newChat.error" })
        #expect(!elements.contains { $0.id == "newChat.directory" && $0.label.contains("old") })
        #expect(elements.contains { $0.button && $0.label == String(localized: "Start Chat") && !$0.enabled })
    }

    @Test func missingRememberedFolderDoesNotOverrideLiveRecentDirectory() async throws {
        let machine = try decodeMachine(id: "stale", name: "Work Mac", home: "/home/alice")
        for appearance in [ColorScheme.light, .dark] {
            let elements = try await renderNewChat(
                machine: machine,
                dirsJSON: #"{"path":"/home/alice","entries":[],"recent":[{"path":"/home/alice/project","name":"project"}]}"#,
                savedCwd: "/home/alice/gone",
                statJSON: #"{"stats":[{"path":"/home/alice/gone","kind":"missing","missing_confirmed":true}]}"#,
                appearance: appearance,
                shotName: "recovered-\(appearance == .dark ? "dark" : "light")"
            )
            let folder = try #require(elements.first { $0.id == "newChat.directory" })
            #expect(folder.label.contains("project"))
            #expect(!folder.label.contains("gone"))
            #expect(elements.contains { $0.button && $0.label == String(localized: "Start Chat") && $0.enabled })
        }
    }

    @Test func missingSessionFolderFallsBackToHome() async throws {
        let machine = try decodeMachine(id: "stale-history", name: "Work Mac", home: "/home/alice")
        let session = try decodeSession(machineID: machine.id, sessionID: "old", cwd: "/old")
        let elements = try await renderNewChat(
            machine: machine,
            dirsJSON: #"{"path":"/home/alice","entries":[],"recent":[]}"#,
            sessions: [session],
            statJSON: #"{"stats":[{"path":"/old","kind":"file"}]}"#
        )
        #expect(elements.first { $0.id == "newChat.directory" }?.label.contains("alice") == true)
    }

    @Test func ambiguousStatDoesNotForgetRememberedFolder() async throws {
        let machine = try decodeMachine(id: "unconfirmed", name: "Work Mac", home: "/home/alice")
        let elements = try await renderNewChat(
            machine: machine,
            dirsJSON: #"{"path":"/home/alice","entries":[],"recent":[]}"#,
            savedCwd: "/remembered",
            statJSON: #"{"stats":[{"path":"/remembered","kind":"missing"},{"path":"/other","kind":"file"}]}"#
        )
        #expect(elements.first { $0.id == "newChat.directory" }?.label.contains("remembered") == true)
    }

    @Test func cacheFoldersAreNeverImplicitProjectDefaults() {
        #expect(NewAgentStart.usableProjectFolder("/home/me/.cache/run/tmp") == nil)
        #expect(NewAgentStart.usableProjectFolder("/home/me/.cache-repos/project") != nil)
        #expect(NewAgentStart.validAbsoluteFolder("/home/me/.cache/run/tmp") != nil)
    }

    @Test func newComputerWithoutRecentFoldersFallsBackToMachineHomeAndEnablesStart() async throws {
        let machine = try decodeMachine(id: "fresh", name: "Fresh Mac", home: "/home/alice")
        let scheme: ColorScheme = ProcessInfo.processInfo.environment["PERSONA_SHOTS_APPEARANCE"] == "dark" ? .dark : .light
        let suffix = scheme == .dark ? "dark" : "light"
        let elements = try await renderNewChat(
            machine: machine,
            dirsJSON: #"{"path":"/home/alice","parent":"/home","entries":[],"recent":[]}"#,
            appearance: scheme,
            shotName: "new-agent-home-fallback-\(suffix)"
        )
        let directory = try #require(elements.first { $0.id == "newChat.directory" })
        #expect(directory.label.contains("alice"), "expected home folder name in directory row, got: \(directory.label)")
        let start = try #require(elements.first { $0.button && $0.label == String(localized: "Start Chat") })
        #expect(start.enabled, "Start Chat must be enabled when a fresh computer falls back to its home folder")
        #expect(!elements.contains { $0.id == "newChat.notReady" })
    }

    @Test func newComputerWithoutMachineHomeFallsBackToDirsPathAndEnablesStart() async throws {
        let machine = try decodeMachine(id: "fresh-no-home", name: "Fresh Box", home: nil)
        let elements = try await renderNewChat(
            machine: machine,
            dirsJSON: #"{"path":"/Users/alice","parent":"/Users","entries":[],"recent":[]}"#
        )
        let directory = try #require(elements.first { $0.id == "newChat.directory" })
        #expect(directory.label.contains("alice"), "expected /dirs path name in directory row, got: \(directory.label)")
        let start = try #require(elements.first { $0.button && $0.label == String(localized: "Start Chat") })
        #expect(start.enabled, "Start Chat must be enabled when falling back to /dirs home path")
        #expect(!elements.contains { $0.id == "newChat.notReady" })
    }

    @Test func newComputerWithNoUsableFolderExplainsWhyStartIsDisabled() async throws {
        let machine = try decodeMachine(id: "fresh-empty", name: "Empty Box", home: nil)
        let scheme: ColorScheme = ProcessInfo.processInfo.environment["PERSONA_SHOTS_APPEARANCE"] == "dark" ? .dark : .light
        let suffix = scheme == .dark ? "dark" : "light"
        let elements = try await renderNewChat(
            machine: machine,
            dirsJSON: #"{"path":"","entries":[],"recent":[]}"#,
            appearance: scheme,
            shotName: "new-agent-no-folder-blocked-\(suffix)"
        )
        let start = try #require(elements.first { $0.button && $0.label == String(localized: "Start Chat") })
        #expect(!start.enabled, "Start Chat must stay disabled when no directory can be resolved")
        let reason = try #require(elements.first { $0.id == "newChat.notReady" },
                                  "notReadyReason must explain why Start Chat is disabled")
        #expect(reason.label.contains(String(localized: "Choose a directory first")), "got reason: \(reason.label)")
    }

    @Test func newComputerSkipsInvalidAndScratchEntriesAndBlankSavedFolder() async throws {
        let machine = try decodeMachine(id: "fresh-scratch", name: "Fresh Mac", home: "/home/alice")
        let elements = try await renderNewChat(
            machine: machine,
            dirsJSON: """
            {"path":"/home/alice","parent":"/home","entries":[],"recent":[
                {"path":"relative-dir","name":"rel"},
                {"path":"~/code","name":"tilde"},
                {"path":"/Users/alice/Documents/Codex/2026-11-12/temp","name":"temp"}
            ]}
            """,
            savedCwd: ""
        )
        let directory = try #require(elements.first { $0.id == "newChat.directory" })
        #expect(directory.label.contains("alice"), "expected fallback to home folder, got: \(directory.label)")
        let start = try #require(elements.first { $0.button && $0.label == String(localized: "Start Chat") })
        #expect(start.enabled)
        #expect(!elements.contains { $0.id == "newChat.notReady" })
    }

    @Test func newComputerUsesSessionHistoryBeforeHomeWhenRecentIsEmpty() async throws {
        let machine = try decodeMachine(id: "fresh-sessions", name: "Fresh Mac", home: "/home/alice")
        let sessions = [
            try decodeSession(machineID: "fresh-sessions", sessionID: "a1", cwd: "/home/alice/.persona/assistant", assistant: true, updatedAt: "2026-12-02T12:00:00Z"),
            try decodeSession(machineID: "fresh-sessions", sessionID: "s1", cwd: "/home/alice/code/older", updatedAt: "2026-12-01T08:00:00Z"),
            try decodeSession(machineID: "fresh-sessions", sessionID: "s2", cwd: "/home/alice/code/newest", updatedAt: "2026-12-02T10:00:00Z"),
        ]
        let elements = try await renderNewChat(
            machine: machine,
            dirsJSON: #"{"path":"/home/alice","parent":"/home","entries":[],"recent":[]}"#,
            sessions: sessions
        )
        let directory = try #require(elements.first { $0.id == "newChat.directory" })
        #expect(directory.label.contains("newest"), "expected newest session folder, got: \(directory.label)")
        let start = try #require(elements.first { $0.button && $0.label == String(localized: "Start Chat") })
        #expect(start.enabled)
    }

    // MARK: - Pure default-folder resolution tests

    @Test func validAbsoluteFolderAcceptsPosixWindowsAndUncAndRejectsInvalid() {
        #expect(NewAgentStart.validAbsoluteFolder(" /home/me/code ") == "/home/me/code")
        #expect(NewAgentStart.validAbsoluteFolder("/") == "/")
        #expect(NewAgentStart.validAbsoluteFolder(#"C:\Users\me"#) == #"C:\Users\me"#)
        #expect(NewAgentStart.validAbsoluteFolder(#"C:\"#) == #"C:\"#)
        #expect(NewAgentStart.validAbsoluteFolder("D:/work/app") == "D:/work/app")
        #expect(NewAgentStart.validAbsoluteFolder(#"\\server\share\repo"#) == #"\\server\share\repo"#)
        #expect(NewAgentStart.validAbsoluteFolder("//server/share") == "//server/share")

        #expect(NewAgentStart.validAbsoluteFolder(nil) == nil)
        #expect(NewAgentStart.validAbsoluteFolder("") == nil)
        #expect(NewAgentStart.validAbsoluteFolder("   ") == nil)
        #expect(NewAgentStart.validAbsoluteFolder("sample-project") == nil)
        #expect(NewAgentStart.validAbsoluteFolder("~") == nil)
        #expect(NewAgentStart.validAbsoluteFolder("~/code") == nil)
        #expect(NewAgentStart.validAbsoluteFolder("C:") == nil)
        #expect(NewAgentStart.validAbsoluteFolder("C:relative") == nil)
        #expect(NewAgentStart.validAbsoluteFolder(#"\\"#) == nil)
        #expect(NewAgentStart.validAbsoluteFolder(#"\\server"#) == nil)
        #expect(NewAgentStart.validAbsoluteFolder(#"\\server\"#) == nil)
        #expect(NewAgentStart.validAbsoluteFolder("//./share") == nil)
        #expect(NewAgentStart.validAbsoluteFolder("//server/..") == nil)
        #expect(NewAgentStart.validAbsoluteFolder("///") == nil)
        #expect(NewAgentStart.validAbsoluteFolder("/home/me\0/bad") == nil)
    }

    @Test func codexScratchFoldersAreSkippedOnPosixAndWindows() {
        #expect(NewAgentStart.isCodexScratchFolder("/Users/me/Documents/Codex/2026-11-12/temp"))
        #expect(NewAgentStart.isCodexScratchFolder("/Users/me/Documents/Codex/2026-11-12/temp/."))
        #expect(NewAgentStart.isCodexScratchFolder(#"C:\Users\me\Documents\Codex\2026-11-12\temp"#))
        #expect(NewAgentStart.isCodexScratchFolder(#"C:\Users\me\documents\codex\2026-11-12\temp"#))
        #expect(!NewAgentStart.isCodexScratchFolder("/Users/me/Documents/Codex/notes/project"))
        #expect(!NewAgentStart.isCodexScratchFolder("/Users/me/code/persona"))
    }

    @Test func recentDirFolderPrefersPrimaryOverWorktreesAndSkipsInvalidAndScratch() {
        let picked = NewAgentStart.recentDirFolder([
            RecentDir(path: "relative-dir", name: "rel"),
            RecentDir(path: "~/code", name: "tilde"),
            RecentDir(path: "/Users/me/Documents/Codex/2026-11-12/temp", name: "temp"),
            RecentDir(path: "/srv/app_worktrees/feat-1", name: "feat-1"),
            RecentDir(path: "/srv/work/project", name: "project"),
        ])
        #expect(picked == "/srv/work/project")

        // Falls back to a worktree when only worktrees exist.
        let worktreeOnly = NewAgentStart.recentDirFolder([
            RecentDir(path: "/srv/app_worktrees/feat-1", name: "feat-1"),
        ])
        #expect(worktreeOnly == "/srv/app_worktrees/feat-1")

        #expect(NewAgentStart.isWorktreePath("/srv/app_worktrees/feat-1"))
        #expect(NewAgentStart.isWorktreePath("/srv/app-worktrees/feat-1"))
        #expect(NewAgentStart.isWorktreePath("/srv/.worktrees/feat-1"))
        #expect(NewAgentStart.isWorktreePath("/srv/worktrees/feat-1"))
        #expect(!NewAgentStart.isWorktreePath("/srv/_worktrees/feat-1"))
        #expect(!NewAgentStart.isWorktreePath("/srv/work/project"))
    }

    @Test func recentSessionFolderPicksNewestNonAssistantPrimaryDirectoryForTargetMachine() throws {
        let target = MachineRef(id: "pc")
        let picked = NewAgentStart.recentSessionFolder([
            try decodeSession(machineID: "other", sessionID: "o", cwd: "/other/repo", updatedAt: "2026-12-02T12:00:00Z"),
            try decodeSession(machineID: "pc", sessionID: "other-group", cwd: "/other-group/repo", updatedAt: "2026-12-02T12:00:00Z", group: "hub-b"),
            try decodeSession(machineID: "pc", sessionID: "a", cwd: "/home/me/.persona/assistant", assistant: true, updatedAt: "2026-12-02T12:00:00Z"),
            try decodeSession(machineID: "pc", sessionID: "arch", cwd: "/home/me/archived", archived: true, updatedAt: "2026-12-02T12:00:00Z"),
            try decodeSession(machineID: "pc", sessionID: "scratch", cwd: "/Users/me/Documents/Codex/2026-11-12/temp", updatedAt: "2026-12-02T12:00:00Z"),
            try decodeSession(machineID: "pc", sessionID: "wt", cwd: "/home/me/app_worktrees/wt1", updatedAt: "2026-12-02T11:00:00Z"),
            try decodeSession(machineID: "pc", sessionID: "old", cwd: "/home/me/old-app", updatedAt: "2026-12-01T08:00:00Z"),
            try decodeSession(machineID: "pc", sessionID: "new", cwd: "/home/me/new-app", updatedAt: "2026-12-02T09:00:00Z"),
        ], machine: target)
        #expect(picked == "/home/me/new-app")
    }

    @Test func defaultFolderFollowsRememberedThenRecentThenSessionsThenHomeThenDirsPath() throws {
        let ref = MachineRef(id: "fresh")
        let session = try decodeSession(machineID: "fresh", sessionID: "s1", cwd: "/home/me/from-session", updatedAt: "2026-12-02T09:00:00Z")
        let recent = [RecentDir(path: "/home/me/from-recent", name: "from-recent")]

        // 1. Valid remembered folder wins.
        #expect(NewAgentStart.defaultFolder(
            saved: "/home/me/saved", recent: recent, sessions: [session],
            machine: ref, machineHome: "/home/me", dirsPath: "/dirs/home"
        ) == "/home/me/saved")

        // 2. Invalid/blank/scratch remembered folder falls through to recent.
        for badSaved in [nil, "", "   ", "relative", "~/code", "/Users/me/Documents/Codex/2026-11-12/temp"] {
            #expect(NewAgentStart.defaultFolder(
                saved: badSaved, recent: recent, sessions: [session],
                machine: ref, machineHome: "/home/me", dirsPath: "/dirs/home"
            ) == "/home/me/from-recent")
        }

        // 3. No usable recent -> falls through to session history.
        #expect(NewAgentStart.defaultFolder(
            saved: nil, recent: [RecentDir(path: "relative", name: "rel")], sessions: [session],
            machine: ref, machineHome: "/home/me", dirsPath: "/dirs/home"
        ) == "/home/me/from-session")

        // 4. Brand-new computer (no recent, no sessions) -> Machine.home.
        #expect(NewAgentStart.defaultFolder(
            saved: nil, recent: [], sessions: [],
            machine: ref, machineHome: "/home/me", dirsPath: "/dirs/home"
        ) == "/home/me")

        // 5. Missing/invalid Machine.home -> dirs.path.
        #expect(NewAgentStart.defaultFolder(
            saved: nil, recent: [], sessions: [],
            machine: ref, machineHome: nil, dirsPath: "/Users/alice"
        ) == "/Users/alice")
        #expect(NewAgentStart.defaultFolder(
            saved: nil, recent: [], sessions: [],
            machine: ref, machineHome: "not-absolute", dirsPath: #"C:\Users\alice"#
        ) == #"C:\Users\alice"#)

        // 6. No usable folder anywhere -> "".
        #expect(NewAgentStart.defaultFolder(
            saved: "", recent: [RecentDir(path: "/Users/me/Documents/Codex/2026-11-12/temp", name: "temp")], sessions: [],
            machine: ref, machineHome: "", dirsPath: "relative"
        ) == "")
    }

    // MARK: - Readiness & notReadyReason coverage

    @Test func readinessAndNotReadyReasonCoverEveryDisabledCondition() throws {
        // Ready states have no blocking reason.
        #expect(NewAgentStart.isReady(readyInput()))
        #expect(NewAgentStart.notReadyReason(readyInput()) == nil)
        #expect(NewAgentStart.isReady(readyInput(cwd: "", desktopScratch: true)))
        #expect(NewAgentStart.notReadyReason(readyInput(cwd: "", desktopScratch: true)) == nil)
        #expect(NewAgentStart.isReady(readyInput(launcher: "", unifiedModels: true)))

        // Transient starting suppresses notReadyReason because the button itself shows Starting….
        #expect(!NewAgentStart.isReady(readyInput(starting: true)))
        #expect(NewAgentStart.notReadyReason(readyInput(starting: true, cwd: "")) == nil)

        // Loading folders/launchers or unsettled defaults disable Start with an explicit localized reason.
        let loadingExpected = String(localized: "Loading this computer's folders and launchers…")
        #expect(!NewAgentStart.isReady(readyInput(loading: true)))
        #expect(NewAgentStart.startBlocker(readyInput(loading: true)) == .init(kind: .loadingMachine, message: loadingExpected))
        #expect(!NewAgentStart.isReady(readyInput(defaultsLoaded: false)))
        #expect(NewAgentStart.startBlocker(readyInput(defaultsLoaded: false)) == .init(kind: .loadingMachine, message: loadingExpected))

        // Preset model options not ready yet.
        let presetExpected = String(localized: "Loading the preset's model options…")
        #expect(!NewAgentStart.isReady(readyInput(presetNeedsModels: true)))
        #expect(NewAgentStart.startBlocker(readyInput(presetNeedsModels: true)) == .init(kind: .presetNeedsModels, message: presetExpected))

        // Every non-transient disabled condition gives a concrete localized reason and kind.
        #expect(NewAgentStart.startBlocker(readyInput(hasMachine: false, hasPreset: true)) == .init(kind: .machineMissing, message: String(localized: "Can't find the computer this space is on")))
        #expect(NewAgentStart.startBlocker(readyInput(hasMachine: false, hasMachinesShown: false)) == .init(kind: .machineMissing, message: String(localized: "No computers available yet")))
        #expect(NewAgentStart.startBlocker(readyInput(hasMachine: false, hasMachinesShown: true)) == .init(kind: .machineMissing, message: String(localized: "Choose a computer first")))
        #expect(NewAgentStart.startBlocker(readyInput(machineOnline: false, hasOnlineMachine: false)) == .init(kind: .machineOffline, message: String(localized: "This computer is offline")))
        #expect(NewAgentStart.startBlocker(readyInput(machineOnline: false, hasOnlineMachine: true)) == .init(kind: .machineOffline, message: String(localized: "This computer is offline. Choose one that's online.")))

        // Empty or whitespace cwd without desktopScratch -> explicit folder reason.
        #expect(!NewAgentStart.isReady(readyInput(cwd: "")))
        #expect(NewAgentStart.startBlocker(readyInput(cwd: "")) == .init(kind: .directoryMissing, message: String(localized: "Choose a directory first")))
        #expect(!NewAgentStart.isReady(readyInput(cwd: "   ")))
        #expect(NewAgentStart.startBlocker(readyInput(cwd: "   ")) == .init(kind: .directoryMissing, message: String(localized: "Choose a directory first")))

        // Launcher, Codex prompt, orchestrator (real validator output), and attachment holds (real FirstMessage.hold output).
        #expect(NewAgentStart.startBlocker(readyInput(launcher: "", hasLaunchers: false)) == .init(kind: .launcherMissing, message: String(localized: "This computer has no launchers")))
        #expect(NewAgentStart.startBlocker(readyInput(launcher: "", hasLaunchers: true)) == .init(kind: .launcherMissing, message: String(localized: "Choose a launcher first")))
        #expect(NewAgentStart.startBlocker(readyInput(codexNeedsMessage: true)) == .init(kind: .codexNeedsMessage, message: String(localized: "Codex needs a first message")))

        let recursiveOrch = OrchestratorModelLogic.validationProblems(
            for: OrchestratorConfig(planner: "orchestrator", executor: nil),
            selectedModel: "orchestrator",
            models: []
        ).first
        let invalidOrch = OrchestratorModelLogic.validationProblems(
            for: OrchestratorConfig(planner: "bad model id with spaces", executor: nil),
            selectedModel: "orchestrator",
            models: []
        ).first
        #expect(recursiveOrch != nil && invalidOrch != nil)
        #expect(NewAgentStart.startBlocker(readyInput(orchestratorProblem: recursiveOrch)) == .init(kind: .orchestratorInvalid, message: recursiveOrch!))
        #expect(NewAgentStart.startBlocker(readyInput(orchestratorProblem: invalidOrch)) == .init(kind: .orchestratorInvalid, message: invalidOrch!))

        for hold in [
            FirstMessage.hold(codex: true, attached: true, uploading: false),
            FirstMessage.hold(codex: false, omp: true, attached: true, uploading: false),
            FirstMessage.hold(codex: false, attached: false, uploading: true),
        ] {
            let reason = try #require(hold)
            #expect(NewAgentStart.startBlocker(readyInput(attachmentsHold: reason)) == .init(kind: .attachmentsHold, message: reason))
        }

        // Priority order: machine > offline > loading > preset models > directory > launcher > codex prompt > orchestrator > attachments.
        #expect(NewAgentStart.startBlocker(readyInput(hasMachine: false, machineOnline: false, loading: true, presetNeedsModels: true, cwd: ""))?.kind == .machineMissing)
        #expect(NewAgentStart.startBlocker(readyInput(machineOnline: false, loading: true, presetNeedsModels: true, cwd: ""))?.kind == .machineOffline)
        #expect(NewAgentStart.startBlocker(readyInput(loading: true, presetNeedsModels: true, cwd: ""))?.kind == .loadingMachine)
        #expect(NewAgentStart.startBlocker(readyInput(presetNeedsModels: true, cwd: "", launcher: ""))?.kind == .presetNeedsModels)
        #expect(NewAgentStart.startBlocker(readyInput(cwd: "", launcher: "", codexNeedsMessage: true))?.kind == .directoryMissing)
        #expect(NewAgentStart.startBlocker(readyInput(launcher: "", codexNeedsMessage: true, orchestratorProblem: invalidOrch))?.kind == .launcherMissing)
        #expect(NewAgentStart.startBlocker(readyInput(codexNeedsMessage: true, orchestratorProblem: invalidOrch, attachmentsHold: "Uploading"))?.kind == .codexNeedsMessage)
        #expect(NewAgentStart.startBlocker(readyInput(orchestratorProblem: invalidOrch, attachmentsHold: "Uploading"))?.kind == .orchestratorInvalid)

        // Invariant: no non-starting disabled input can ever lack a non-empty explanation.
        let blockedSamples: [NewAgentStart.ReadinessInput] = [
            readyInput(hasMachine: false, hasPreset: true),
            readyInput(hasMachine: false, hasMachinesShown: false),
            readyInput(hasMachine: false, hasMachinesShown: true),
            readyInput(machineOnline: false, hasOnlineMachine: false),
            readyInput(machineOnline: false, hasOnlineMachine: true),
            readyInput(loading: true),
            readyInput(defaultsLoaded: false),
            readyInput(presetNeedsModels: true),
            readyInput(cwd: ""),
            readyInput(cwd: "  \n "),
            readyInput(launcher: "", hasLaunchers: false),
            readyInput(launcher: "", hasLaunchers: true),
            readyInput(codexNeedsMessage: true),
            readyInput(orchestratorProblem: recursiveOrch),
            readyInput(attachmentsHold: FirstMessage.hold(codex: true, attached: true, uploading: false)),
        ]
        for sample in blockedSamples {
            #expect(!NewAgentStart.isReady(sample))
            let blocker = try #require(NewAgentStart.startBlocker(sample))
            #expect(!blocker.message.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
            #expect(NewAgentStart.notReadyReason(sample) == blocker.message)
        }
    }

    @Test func loadingMachineExplainsWhyStartIsDisabledWhileAwaitingDirs() async throws {
        try automation(true)
        defer { try? automation(false) }

        let machine = try decodeMachine(id: "slow-box", name: "Slow Box", home: "/home/alice")
        let defaults = UserDefaults.standard
        let keys = ["newChat.machine", "cwd.slow-box", "launcher.slow-box", "mode.slow-box", "effort.slow-box"]
        let previous = Dictionary(uniqueKeysWithValues: keys.map { ($0, defaults.object(forKey: $0)) })
        defer {
            for key in keys {
                if let value = previous[key] ?? nil { defaults.set(value, forKey: key) }
                else { defaults.removeObject(forKey: key) }
            }
        }
        for key in keys { defaults.removeObject(forKey: key) }
        defaults.set("slow-box", forKey: "newChat.machine")

        let hub = FakeHub()
        hub.on("GET", "/api/v1/machines/slow-box/launchers", json: #"{"launchers":[{"name":"claude"}]}"#)
        hub.on("GET", "/api/v1/workspaces", json: #"{"workspaces":[]}"#)
        var releaseDirs: CheckedContinuation<Data, Error>?
        hub.onAsync("GET", "/api/v1/machines/slow-box/dirs") { _ in
            try await withCheckedThrowingContinuation { cont in
                releaseDirs = cont
            }
        }
        defer {
            releaseDirs?.resume(returning: Data(#"{"path":"/home/alice","parent":"/home","entries":[],"recent":[]}"#.utf8))
            releaseDirs = nil
        }

        let stateDir = FileManager.default.temporaryDirectory.appending(path: "new-agent-loading-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: stateDir) }
        let model = AppModel(stateFolder: stateDir)
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.replaceMachines("", [machine])

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        let scheme: ColorScheme = ProcessInfo.processInfo.environment["PERSONA_SHOTS_APPEARANCE"] == "dark" ? .dark : .light
        window.rootViewController = UIHostingController(rootView: NewChatView { _ in }
            .environment(model)
            .environment(\.colorScheme, scheme))
        window.overrideUserInterfaceStyle = scheme == .dark ? .dark : .light
        window.backgroundColor = .systemBackground
        window.isHidden = false
        window.layoutIfNeeded()
        defer { window.isHidden = true }

        let startTitle = String(localized: "Start Chat")
        var elements = windowElements(in: window)
        for _ in 0..<50 {
            let dirsInFlight = !hub.sent("GET", "/api/v1/machines/slow-box/dirs").isEmpty
            let hasStart = elements.contains { $0.traits.contains(.button) && $0.label == startTitle }
            if dirsInFlight && hasStart {
                try await Task.sleep(for: .milliseconds(150))
                window.layoutIfNeeded()
                elements = windowElements(in: window)
                break
            }
            try await Task.sleep(for: .milliseconds(100))
            window.layoutIfNeeded()
            elements = windowElements(in: window)
        }
        let suffix = scheme == .dark ? "dark" : "light"
        shot(window, "new-agent-loading-blocked-\(suffix)")

        let start = try #require(elements.first { $0.traits.contains(.button) && $0.label == startTitle })
        #expect(start.traits.contains(.notEnabled), "Start Chat must be disabled while machine folders/launchers are loading")
        let reason = try #require(elements.first { $0.id == "newChat.notReady" },
                                  "Start Chat must show a loading reason above the button rather than silently greying out")
        #expect(reason.label.contains(String(localized: "Loading this computer's folders and launchers…")), "got reason: \(reason.label)")

        // Once /dirs finishes, home fallback populates and Start Chat becomes enabled with no blocker card.
        releaseDirs?.resume(returning: Data(#"{"path":"/home/alice","parent":"/home","entries":[],"recent":[]}"#.utf8))
        releaseDirs = nil
        for _ in 0..<30 {
            try await Task.sleep(for: .milliseconds(100))
            window.layoutIfNeeded()
            elements = windowElements(in: window)
            if let settledStart = elements.first(where: { $0.traits.contains(.button) && $0.label == startTitle }),
               !settledStart.traits.contains(.notEnabled) {
                break
            }
        }
        let settledStart = try #require(elements.first { $0.traits.contains(.button) && $0.label == startTitle })
        #expect(!settledStart.traits.contains(.notEnabled), "Start Chat must become enabled once loading completes")
        #expect(!elements.contains { $0.id == "newChat.notReady" })
    }

    @Test func hubLoadErrorShowsErrorWithoutDuplicateLoadingReason() async throws {
        try automation(true)
        defer { try? automation(false) }

        let machine = try decodeMachine(id: "err-box", name: "Error Box", home: "/home/alice")
        let defaults = UserDefaults.standard
        let keys = ["newChat.machine", "cwd.err-box", "launcher.err-box", "mode.err-box", "effort.err-box"]
        let previous = Dictionary(uniqueKeysWithValues: keys.map { ($0, defaults.object(forKey: $0)) })
        defer {
            for key in keys {
                if let value = previous[key] ?? nil { defaults.set(value, forKey: key) }
                else { defaults.removeObject(forKey: key) }
            }
        }
        for key in keys { defaults.removeObject(forKey: key) }
        defaults.set("err-box", forKey: "newChat.machine")

        let hub = FakeHub()
        hub.on("GET", "/api/v1/machines/err-box/launchers", json: #"{"launchers":[{"name":"claude"}]}"#)
        hub.on("GET", "/api/v1/machines/err-box/dirs") { _ in
            throw APIError(status: 502, message: "node unavailable")
        }
        hub.on("GET", "/api/v1/workspaces", json: #"{"workspaces":[]}"#)

        let stateDir = FileManager.default.temporaryDirectory.appending(path: "new-agent-error-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: stateDir) }
        let model = AppModel(stateFolder: stateDir)
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.replaceMachines("", [machine])

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.rootViewController = UIHostingController(rootView: NewChatView { _ in }.environment(model))
        window.isHidden = false
        window.layoutIfNeeded()
        defer { window.isHidden = true }

        let startTitle = String(localized: "Start Chat")
        var elements = windowElements(in: window)
        for _ in 0..<50 {
            if elements.contains(where: { $0.id == "newChat.error" }) { break }
            try await Task.sleep(for: .milliseconds(100))
            window.layoutIfNeeded()
            elements = windowElements(in: window)
        }
        let start = try #require(elements.first { $0.traits.contains(.button) && $0.label == startTitle })
        #expect(start.traits.contains(.notEnabled))
        #expect(elements.contains { $0.id == "newChat.error" }, "hub failure must show error card above disabled Start Chat")
        #expect(!elements.contains { $0.id == "newChat.notReady" }, "loading card must not duplicate the hub load error")
    }

    @Test func offlineComputerComingOnlineLoadsHomeAndEnablesStart() async throws {
        try automation(true)
        defer { try? automation(false) }

        let offline = try decodeMachine(id: "rejoin-box", name: "Rejoin Box", online: false, home: "/home/alice")
        let online = try decodeMachine(id: "rejoin-box", name: "Rejoin Box", online: true, home: "/home/alice")
        let defaults = UserDefaults.standard
        let keys = ["newChat.machine", "cwd.rejoin-box", "launcher.rejoin-box", "mode.rejoin-box", "effort.rejoin-box"]
        let previous = Dictionary(uniqueKeysWithValues: keys.map { ($0, defaults.object(forKey: $0)) })
        defer {
            for key in keys {
                if let value = previous[key] ?? nil { defaults.set(value, forKey: key) }
                else { defaults.removeObject(forKey: key) }
            }
        }
        for key in keys { defaults.removeObject(forKey: key) }
        defaults.set("rejoin-box", forKey: "newChat.machine")

        let hub = FakeHub()
        hub.on("GET", "/api/v1/machines/rejoin-box/launchers", json: #"{"launchers":[{"name":"claude"}]}"#)
        hub.on("GET", "/api/v1/machines/rejoin-box/dirs", json: #"{"path":"/home/alice","parent":"/home","entries":[],"recent":[]}"#)
        hub.on("GET", "/api/v1/workspaces", json: #"{"workspaces":[]}"#)

        let stateDir = FileManager.default.temporaryDirectory.appending(path: "new-agent-rejoin-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: stateDir) }
        let model = AppModel(stateFolder: stateDir)
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.replaceMachines("", [offline])

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.rootViewController = UIHostingController(rootView: NewChatView { _ in }.environment(model))
        window.isHidden = false
        window.layoutIfNeeded()
        defer { window.isHidden = true }

        let startTitle = String(localized: "Start Chat")
        var elements = windowElements(in: window)
        for _ in 0..<30 {
            if elements.contains(where: { $0.id == "newChat.notReady" }) { break }
            try await Task.sleep(for: .milliseconds(100))
            window.layoutIfNeeded()
            elements = windowElements(in: window)
        }
        let offlineReason = try #require(elements.first { $0.id == "newChat.notReady" })
        #expect(offlineReason.label.contains(String(localized: "This computer is offline")))

        // Computer comes online while the sheet is open: loadMachine re-runs, fills home, enables Start Chat.
        model.replaceMachines("", [online])
        for _ in 0..<40 {
            try await Task.sleep(for: .milliseconds(100))
            window.layoutIfNeeded()
            elements = windowElements(in: window)
            if let start = elements.first(where: { $0.traits.contains(.button) && $0.label == startTitle }),
               !start.traits.contains(.notEnabled) {
                break
            }
        }
        let start = try #require(elements.first { $0.traits.contains(.button) && $0.label == startTitle })
        #expect(!start.traits.contains(.notEnabled), "Start Chat must enable after the computer comes online")
        #expect(!elements.contains { $0.id == "newChat.notReady" })
    }

    @Test func offlineComputerExplainsWhyStartIsDisabled() async throws {
        let machine = try decodeMachine(id: "offline-box", name: "Offline Box", online: false, home: "/home/alice")
        let scheme: ColorScheme = ProcessInfo.processInfo.environment["PERSONA_SHOTS_APPEARANCE"] == "dark" ? .dark : .light
        let suffix = scheme == .dark ? "dark" : "light"
        let elements = try await renderNewChat(
            machine: machine,
            dirsJSON: #"{"path":"/home/alice","parent":"/home","entries":[],"recent":[]}"#,
            appearance: scheme,
            shotName: "new-agent-offline-blocked-\(suffix)"
        )
        let start = try #require(elements.first { $0.button && $0.label == String(localized: "Start Chat") })
        #expect(!start.enabled)
        let reason = try #require(elements.first { $0.id == "newChat.notReady" })
        #expect(reason.label.contains(String(localized: "This computer is offline")), "got reason: \(reason.label)")
    }

    @Test func computerWithNoLaunchersExplainsWhyStartIsDisabled() async throws {
        let machine = try decodeMachine(id: "no-launchers", name: "Bare Box", home: "/home/alice")
        let elements = try await renderNewChat(
            machine: machine,
            dirsJSON: #"{"path":"/home/alice","parent":"/home","entries":[],"recent":[]}"#,
            launchersJSON: #"{"launchers":[]}"#
        )
        let start = try #require(elements.first { $0.button && $0.label == String(localized: "Start Chat") })
        #expect(!start.enabled)
        let reason = try #require(elements.first { $0.id == "newChat.notReady" })
        #expect(reason.label.contains(String(localized: "This computer has no launchers")), "got reason: \(reason.label)")
    }

    @Test func codexWithoutRequiredFirstMessageExplainsWhyStartIsDisabled() async throws {
        let machine = try decodeMachine(id: "codex-box", name: "Codex Box", home: "/home/alice")
        let scheme: ColorScheme = ProcessInfo.processInfo.environment["PERSONA_SHOTS_APPEARANCE"] == "dark" ? .dark : .light
        let suffix = scheme == .dark ? "dark" : "light"
        let elements = try await renderNewChat(
            machine: machine,
            dirsJSON: #"{"path":"/home/alice","parent":"/home","entries":[],"recent":[]}"#,
            launchersJSON: #"{"launchers":[{"name":"codex","agent":"codex","prompt_optional":false}]}"#,
            appearance: scheme,
            shotName: "new-agent-codex-prompt-blocked-\(suffix)"
        )
        let start = try #require(elements.first { $0.button && $0.label == String(localized: "Start Chat") })
        #expect(!start.enabled)
        let reason = try #require(elements.first { $0.id == "newChat.notReady" })
        #expect(reason.label.contains(String(localized: "Codex needs a first message")), "got reason: \(reason.label)")
    }
}
