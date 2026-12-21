import Foundation

/// Default folder fallback and Start Chat readiness logic for New Agent (#21342, Refs #21299).
/// Matches the fallback order and filtering in `web/src/lib/new-agent-start.ts`:
/// remembered directory -> node recent directories (primary ahead of worktrees) -> client session history
/// -> node-reported home directory (`Machine.home` / `/dirs` `path`), skipping invalid paths and Codex scratch folders.
nonisolated enum NewAgentStart {
    /// Category of the first condition preventing Start Chat from running (#21356).
    enum BlockerKind: Equatable, Sendable {
        case machineMissing
        case machineOffline
        case loadingMachine
        case presetNeedsModels
        case directoryMissing
        case launcherMissing
        case codexNeedsMessage
        case orchestratorInvalid
        case attachmentsHold
    }

    /// Concrete user-facing reason shown next to Start Chat whenever the button is disabled (except while actively starting).
    struct StartBlocker: Equatable, Sendable {
        var kind: BlockerKind
        var message: String
    }

    /// Inputs for deciding whether Start Chat is enabled and, if not, the first blocking reason.
    struct ReadinessInput: Sendable {
        var hasMachine: Bool
        var machineOnline: Bool
        var hasPreset: Bool
        var hasMachinesShown: Bool
        var hasOnlineMachine: Bool
        var defaultsLoaded: Bool
        var loading: Bool
        var starting: Bool
        var presetNeedsModels: Bool = false
        var cwd: String
        var desktopScratch: Bool
        var launcher: String
        var unifiedModels: Bool
        var hasLaunchers: Bool
        var codexNeedsMessage: Bool
        var orchestratorProblem: String?
        var attachmentsHold: String?
    }

    /// Returns the trimmed path when it is a valid absolute directory (POSIX, Windows drive, or UNC), else nil.
    static func validAbsoluteFolder(_ path: String?) -> String? {
        guard let raw = path?.trimmingCharacters(in: .whitespacesAndNewlines),
              !raw.isEmpty,
              !raw.contains("\0"),
              canonicalDirectory(raw) != nil
        else { return nil }
        return raw
    }

    /// Canonicalizes remote POSIX, Windows drive, and UNC absolute directories, matching web's `directory()`.
    static func canonicalDirectory(_ path: String) -> String? {
        guard !path.isEmpty, !path.contains("\0") else { return nil }
        let chars = Array(path)
        if chars.count >= 2, chars[0].isASCII, chars[0].isLetter, chars[1] == ":" {
            guard chars.count >= 3, chars[2] == "\\" || chars[2] == "/" else { return nil }
            let drive = String(chars[0]).lowercased() + ":"
            let rest = String(chars[2...]).replacingOccurrences(of: "\\", with: "/")
            return drive + cleanPosix(rest)
        }
        if path.hasPrefix("\\\\") || path.hasPrefix("//") {
            let tail = String(path.dropFirst(2)).replacingOccurrences(of: "\\", with: "/")
            let parts = tail.split(separator: "/", omittingEmptySubsequences: false).map(String.init)
            guard parts.count >= 2 else { return nil }
            for head in parts.prefix(2) where head.isEmpty || head == "." || head == ".." {
                return nil
            }
            let root = "//" + parts[0].lowercased() + "/" + parts[1].lowercased()
            let rest = cleanPosix(parts.dropFirst(2).joined(separator: "/"))
            return root + (rest == "/" ? "" : rest)
        }
        guard path.hasPrefix("/") else { return nil }
        return cleanPosix(path)
    }

    /// Whether `path` is a Codex App temporary chat folder (`<home>/Documents/Codex/<yyyy-mm-dd>/<name>`),
    /// canonicalizing `.` / `..` and matching case-insensitively on Windows/UNC paths.
    static func isCodexScratchFolder(_ path: String) -> Bool {
        guard let canonical = canonicalDirectory(path) else {
            return AppGroups.isCodexChatFolder(path)
        }
        let windows = isWindowsCanonical(canonical)
        let parts = canonical.split(separator: "/").map(String.init)
        guard parts.count >= 4 else { return false }
        let n = parts.count
        let docs = windows ? parts[n - 4].lowercased() == "documents" : parts[n - 4] == "Documents"
        let codex = windows ? parts[n - 3].lowercased() == "codex" : parts[n - 3] == "Codex"
        let date = parts[n - 2]
        let isDate = date.count == 10 && date.enumerated().allSatisfy { i, c in
            i == 4 || i == 7 ? c == "-" : c.isASCII && c.isNumber
        }
        return docs && codex && isDate
    }

    /// Whether a candidate folder is usable as an automatic default (valid absolute directory and not a Codex scratch folder).
    static func usableProjectFolder(_ path: String?) -> String? {
        guard let valid = validAbsoluteFolder(path), !isCodexScratchFolder(valid),
              let canonical = canonicalDirectory(valid) else { return nil }
        // Cache contents can disappear at any time. Manual selections are still allowed.
        let key = isWindowsCanonical(canonical) ? canonical.lowercased() : canonical
        return key.split(separator: "/").contains(".cache") ? nil : valid
    }

    /// Whether `path` looks like an ephemeral git worktree directory, matching web's `isWorktreePath`.
    static func isWorktreePath(_ path: String) -> Bool {
        for raw in path.split(whereSeparator: { $0 == "/" || $0 == "\\" }) {
            let segment = raw.lowercased()
            if segment == "worktrees" || segment == ".worktrees" { return true }
            if segment.hasSuffix("_worktrees"), segment.count > "_worktrees".count { return true }
            if segment.hasSuffix("-worktrees"), segment.count > "-worktrees".count { return true }
        }
        return false
    }

    /// Picks the best default folder from node-reported recent directories (primary project folders ahead of worktrees).
    static func recentDirFolder(_ recent: [RecentDir]) -> String? {
        for path in orderedPaths(recent.map(\.path)) {
            if let valid = usableProjectFolder(path) { return valid }
        }
        return nil
    }

    /// Picks the most recently used non-assistant project folder for `machine` from client session history.
    static func recentSessionFolder(_ sessions: [Session], machine: MachineRef) -> String? {
        guard !machine.id.isEmpty, !sessions.isEmpty else { return nil }
        let candidates = sessions.enumerated()
            .filter { _, session in
                session.machineRef == machine
                    && !session.assistant
                    && session.archived != true
                    && usableProjectFolder(session.cwd) != nil
            }
            .sorted { a, b in
                let ta = sessionTimestamp(a.element)
                let tb = sessionTimestamp(b.element)
                return ta != tb ? ta > tb : a.offset < b.offset
            }
            .map { $0.element.cwd.trimmingCharacters(in: .whitespacesAndNewlines) }
        for path in orderedPaths(candidates) {
            if let valid = usableProjectFolder(path) { return valid }
        }
        return nil
    }

    /// Resolves the initial folder when no explicit space preset or project folder is supplied:
    /// 1. Remembered directory (`saved`) if valid and not a Codex scratch folder.
    /// 2. Node-reported recent directories (`recent`), primary folders ahead of worktrees.
    /// 3. Client session history for `machine` (`sessions`), newest non-assistant primary folder ahead of worktrees.
    /// 4. Node-reported user home directory (`machineHome`, falling back to `dirsPath` from `/dirs?path=`).
    /// Returns `""` when no usable folder exists.
    static func defaultFolder(
        saved: String?,
        recent: [RecentDir],
        sessions: [Session],
        machine: MachineRef,
        machineHome: String?,
        dirsPath: String?
    ) -> String {
        if let remembered = usableProjectFolder(saved) { return remembered }
        if let fromRecent = recentDirFolder(recent) { return fromRecent }
        if let fromSession = recentSessionFolder(sessions, machine: machine) { return fromSession }
        if let fromHome = usableProjectFolder(machineHome) { return fromHome }
        if let fromDirs = usableProjectFolder(dirsPath) { return fromDirs }
        return ""
    }

    /// The first condition preventing Start Chat, in priority order; nil when ready (or actively starting,
    /// in which case the button itself displays its starting label and spinner).
    static func startBlocker(_ input: ReadinessInput) -> StartBlocker? {
        guard !input.starting else { return nil }
        // A space's sheet hides the machine and directory rows: say what is wrong, not what to pick.
        if !input.hasMachine {
            if input.hasPreset {
                return StartBlocker(kind: .machineMissing, message: String(localized: "Can't find the computer this space is on"))
            }
            return StartBlocker(
                kind: .machineMissing,
                message: input.hasMachinesShown
                    ? String(localized: "Choose a computer first")
                    : String(localized: "No computers available yet")
            )
        }
        if !input.machineOnline {
            if input.hasPreset || !input.hasOnlineMachine {
                return StartBlocker(kind: .machineOffline, message: String(localized: "This computer is offline"))
            }
            return StartBlocker(kind: .machineOffline, message: String(localized: "This computer is offline. Choose one that's online."))
        }
        if input.loading || !input.defaultsLoaded {
            return StartBlocker(kind: .loadingMachine, message: String(localized: "Loading this computer's folders and launchers…"))
        }
        if input.presetNeedsModels {
            return StartBlocker(kind: .presetNeedsModels, message: String(localized: "Loading the preset's model options…"))
        }
        if input.cwd.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && !input.desktopScratch {
            return StartBlocker(kind: .directoryMissing, message: String(localized: "Choose a directory first"))
        }
        if input.launcher.isEmpty && !input.unifiedModels {
            return StartBlocker(
                kind: .launcherMissing,
                message: input.hasLaunchers
                    ? String(localized: "Choose a launcher first")
                    : String(localized: "This computer has no launchers")
            )
        }
        if input.codexNeedsMessage {
            return StartBlocker(kind: .codexNeedsMessage, message: String(localized: "Codex needs a first message"))
        }
        if let orchError = input.orchestratorProblem?.trimmingCharacters(in: .whitespacesAndNewlines), !orchError.isEmpty {
            return StartBlocker(kind: .orchestratorInvalid, message: orchError)
        }
        if let hold = input.attachmentsHold?.trimmingCharacters(in: .whitespacesAndNewlines), !hold.isEmpty {
            return StartBlocker(kind: .attachmentsHold, message: hold)
        }
        return nil
    }

    /// Nothing missing for Start Chat, and the machine's own launchers, directories, and preset models are ready.
    static func isReady(_ input: ReadinessInput) -> Bool {
        !input.starting && startBlocker(input) == nil
    }

    /// Why Start Chat is greyed out, the first thing missing in `isReady`'s order; nil when ready or starting.
    static func notReadyReason(_ input: ReadinessInput) -> String? {
        startBlocker(input)?.message
    }

    private static func cleanPosix(_ path: String) -> String {
        var parts: [Substring] = []
        for part in path.split(separator: "/") {
            if part.isEmpty || part == "." { continue }
            if part == ".." {
                if !parts.isEmpty { parts.removeLast() }
            } else {
                parts.append(part)
            }
        }
        return "/" + parts.joined(separator: "/")
    }

    private static func isWindowsCanonical(_ canonical: String) -> Bool {
        if canonical.hasPrefix("//") { return true }
        let chars = Array(canonical)
        return chars.count >= 3 && chars[0].isASCII && chars[0].isLetter && chars[1] == ":" && chars[2] == "/"
    }

    private static func normalizeKey(_ path: String) -> String {
        let trimmed = path.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "" }
        if trimmed == "/" { return trimmed }
        let chars = Array(trimmed)
        if chars.count == 3, chars[0].isASCII, chars[0].isLetter, chars[1] == ":", (chars[2] == "\\" || chars[2] == "/") {
            return trimmed
        }
        var result = trimmed[...]
        while let last = result.last, last == "/" || last == "\\" {
            result = result.dropLast()
        }
        return String(result)
    }

    private static func orderedPaths(_ paths: [String]) -> [String] {
        var seen: Set<String> = []
        var primary: [String] = []
        var worktrees: [String] = []
        for raw in paths {
            let key = normalizeKey(raw)
            guard !key.isEmpty, seen.insert(key).inserted else { continue }
            if isWorktreePath(key) {
                worktrees.append(raw)
            } else {
                primary.append(raw)
            }
        }
        return primary + worktrees
    }

    private static func sessionTimestamp(_ session: Session) -> TimeInterval {
        for candidate in [session.updatedAt, session.stateSince, session.startedAt] {
            if let date = candidate, date.isMeaningful {
                return date.timeIntervalSince1970
            }
        }
        return 0
    }
}

nonisolated extension APIClient {
    /// A stat timeout and a private path also return "missing". Only the
    /// owning node's explicit confirmation can invalidate a remembered path.
    func unavailableStartFolders(machine: String, paths: [String]) async -> Set<String> {
        struct Answer: Decodable {
            struct Row: Decodable {
                let path: String
                let kind: String
                let missingConfirmed: Bool?
                enum CodingKeys: String, CodingKey {
                    case path, kind
                    case missingConfirmed = "missing_confirmed"
                }
            }
            let stats: [Row]
        }
        guard !paths.isEmpty,
              let data = try? await request("GET", "/api/v1/machines/\(machine)/stat",
                                            repeated: paths.map { URLQueryItem(name: "path", value: $0) }, timeout: 2),
              let reply = try? JSONDecoder().decode(Answer.self, from: data)
        else { return [] }
        return Set(reply.stats.compactMap { row in
            guard paths.contains(row.path),
                  row.kind == "file" || (row.kind == "missing" && row.missingConfirmed == true)
            else { return nil }
            return row.path
        })
    }
}
