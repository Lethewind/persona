import Foundation

/// The Allow Scripts and Allow Network Access switches the user turned on for an .html file (#38241, docs/apple/ios.md
/// 「File viewer」): kept on this device per file (the Persona server's group, the computer and the file's full path), so
/// Refresh, closing the file and opening it again, or a later launch, show it as the user left it. The `limit` files
/// used last are kept; turning both off forgets the file. Every other file still opens with both off.
public nonisolated struct HTMLPreviewChoices {
    public struct Choice: Codable, Equatable, Sendable {
        public var scripts: Bool
        public var network: Bool
        public init(scripts: Bool, network: Bool) {
            self.scripts = scripts
            self.network = network
        }
        public static let off = Choice(scripts: false, network: false)
    }

    private struct Entry: Codable {
        var file: String
        var choice: Choice
    }

    public static let key = "htmlPreviewChoices"
    public static let limit = 50
    private let defaults: UserDefaults

    public init(defaults: UserDefaults) { self.defaults = defaults }

    /// The key of a file: the same file seen from another session (another working folder) is the same file. A page in an
    /// archive is the archive's path on the computer plus its `entry` path inside it: the same entry in another archive
    /// is another file.
    public static func file(group: String, machine: String, path: String, entry: String? = nil) -> String {
        group + "/" + machine + ":" + path + (entry.map { "!/" + $0 } ?? "")
    }

    public func choice(for file: String) -> Choice {
        entries.first { $0.file == file }?.choice ?? .off
    }

    /// Kept first (the most recent), or forgotten when both are off.
    public func set(_ choice: Choice, for file: String) {
        var list = entries.filter { $0.file != file }
        if choice != .off { list.insert(Entry(file: file, choice: choice), at: 0) }
        defaults.set(try? JSONEncoder().encode(Array(list.prefix(Self.limit))), forKey: Self.key)
    }

    public func forgetAll() { defaults.removeObject(forKey: Self.key) }

    private var entries: [Entry] {
        defaults.data(forKey: Self.key).flatMap { try? JSONDecoder().decode([Entry].self, from: $0) } ?? []
    }
}
