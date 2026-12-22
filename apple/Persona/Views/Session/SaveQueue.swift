import Foundation
import Observation
import SwiftUI

// Save to Files downloads that outlive the app (#37542, docs/apple/ios.md「Large downloads」). The Files page writes each
// download it starts here and takes it off when it is done, cancelled or its page closes; what is left when the app
// starts was cut off by the app going away (killed, or suspended and then ended by iOS). `SavedDownloads` goes on with
// those from the bytes they kept and offers Save to Files when each is whole.

/// One Save to Files download on its way.
nonisolated struct SaveEntry: Codable, Equatable, Sendable, Identifiable {
    var id: UUID
    var group: String
    var machine: String
    var path: String
    var cwd: String
    var name: String
    var size: Int64

    /// The route and query `APIClient.download` fetches it by, the same as the Files page's, so the bytes it kept go on.
    var route: String { "/api/v1/machines/\(machine)/file/download" }
    var query: [String: String] { ["path": path, "cwd": cwd] }
}

/// The entries on disk (Application Support/persona-downloads/save-queue.json), read and written off the main actor,
/// one change at a time.
actor SaveQueueStore {
    static let shared = SaveQueueStore()

    private let file: URL
    private var entries: [SaveEntry]?

    init(file: URL = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
        .appendingPathComponent("persona-downloads", isDirectory: true).appendingPathComponent("save-queue.json")) {
        self.file = file
    }

    func all() -> [SaveEntry] { loaded() }

    func add(_ entry: SaveEntry) {
        var list = loaded().filter { $0.id != entry.id }
        list.append(entry)
        save(list)
    }

    func remove(_ id: UUID) {
        let list = loaded()
        guard list.contains(where: { $0.id == id }) else { return }
        save(list.filter { $0.id != id })
    }

    private func loaded() -> [SaveEntry] {
        if let entries { return entries }
        let read = (try? Data(contentsOf: file)).flatMap { try? JSONDecoder().decode([SaveEntry].self, from: $0) } ?? []
        entries = read
        return read
    }

    private func save(_ list: [SaveEntry]) {
        entries = list
        do {
            try FileManager.default.createDirectory(at: file.deletingLastPathComponent(), withIntermediateDirectories: true)
            if list.isEmpty {
                try? FileManager.default.removeItem(at: file)
            } else {
                try JSONEncoder().encode(list).write(to: file, options: .atomic)
            }
        } catch {
            // A queue that cannot be written only loses going on after a relaunch; the download itself goes on.
        }
    }
}

/// Goes on with the Save to Files downloads the app was killed in the middle of, one at a time, once it starts again,
/// and opens Save to Files (`saving`, shown by the root view) as each is whole.
@MainActor @Observable
final class SavedDownloads {
    static let shared = SavedDownloads()

    /// A finished download waiting for Save to Files; nil when the picker is done.
    private(set) var saving: URL?
    @ObservationIgnored private var started = false
    @ObservationIgnored private let store: SaveQueueStore

    init(store: SaveQueueStore = .shared) {
        self.store = store
    }

    /// At launch: every entry left over, in the order they were started.
    func resume(_ model: AppModel) async {
        guard !started else { return }
        started = true
        for entry in await store.all() {
            await fetch(entry, model: model)
        }
    }

    private func fetch(_ entry: SaveEntry, model: AppModel) async {
        guard let api = await client(entry.group, model: model) else { return } // the hub is gone: kept for the next launch
        let kept = await api.keptDownload(entry.route, query: entry.query)
        let percent = kept.map { Int(Double($0.received) / Double(max($0.total, 1)) * 100) } ?? 0
        model.toast = Toast(String(localized: "Continuing to download “\(entry.name)” from \(percent)%"), style: .info)
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("save-" + entry.id.uuidString, isDirectory: true)
        let url = directory.appendingPathComponent((entry.name as NSString).lastPathComponent)
        let lease = BackgroundTaskLease.begin(named: "save-download")
        defer { lease.end() }
        do {
            try? FileManager.default.removeItem(at: directory)
            try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
            try await api.download(entry.route, query: entry.query, to: url) { _, _ in }
            // Whole: off the queue, as the Files page does, and Save to Files at once (here over whatever is in front).
            await store.remove(entry.id)
            Haptics.tap()
            await waitForSaved()
            saving = url
        } catch {
            try? FileManager.default.removeItem(at: directory)
            if error.isCancellation { return }
            // What a later try can go on from stays queued for the next launch; a file that is gone, or refused, is not.
            if !(error is DownloadInterrupted) { await store.remove(entry.id) }
            model.toast = Toast(String(localized: "Couldn’t download “\(entry.name)”: \(error.localizedDescription)"), style: .error,
                                action: .init(title: String(localized: "Try Again")) { [weak self] in
                                    Task { await self?.fetch(entry, model: model) }
                                })
        }
    }

    /// The group's client, once the app has its paired hubs (at launch they may still be loading).
    private func client(_ group: String, model: AppModel) async -> APIClient? {
        for _ in 0..<60 {
            if let api = model.api(group) { return api }
            try? await Task.sleep(for: .milliseconds(500))
        }
        return nil
    }

    /// One picker at a time: a second download that is whole waits for the first one's Save to Files.
    private func waitForSaved() async {
        while saving != nil { try? await Task.sleep(for: .milliseconds(500)) }
    }

    /// After Save to Files (moved, or not): the folder goes.
    func saved() {
        MachineFileDownload.remove(saving)
        saving = nil
    }
}
