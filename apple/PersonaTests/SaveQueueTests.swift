import Foundation
import Testing
@testable import Persona

/// The Save to Files downloads that outlive the app (#37542, `SaveQueue.swift`).
@MainActor @Suite(.serialized)
struct SaveQueueTests {
    private let file = FileManager.default.temporaryDirectory
        .appendingPathComponent("save-queue-" + UUID().uuidString, isDirectory: true).appendingPathComponent("save-queue.json")

    private func entry(_ name: String, path: String? = nil) -> SaveEntry {
        SaveEntry(id: UUID(), group: "", machine: "example-node", path: path ?? "/videos/" + name, cwd: "", name: name, size: 3)
    }

    @Test func entriesOutliveTheStoreAndNoneLeavesNoFile() async throws {
        let store = SaveQueueStore(file: file)
        let a = entry("a.mp4"), b = entry("b.mp4")
        await store.add(a)
        await store.add(b)
        let relaunched = SaveQueueStore(file: file)
        #expect(await relaunched.all() == [a, b], "in the order they were started")
        await relaunched.remove(a.id)
        #expect(await SaveQueueStore(file: file).all() == [b])
        await relaunched.remove(b.id)
        #expect(!FileManager.default.fileExists(atPath: file.path), "an empty queue keeps no file")
    }

    @Test func aLeftOverDownloadGoesOnAndOpensSaveToFiles() async throws {
        let hub = FakeHub()
        let body = Data("made-up video bytes".utf8)
        hub.on("GET", "/api/v1/machines/example-node/file/download") { _ in body }
        let model = AppModel()
        model.apiForTests = hub.client
        let store = SaveQueueStore(file: file)
        let left = entry("clip.mp4")
        await store.add(left)

        let saves = SavedDownloads(store: store)
        await saves.resume(model)
        let saving = try #require(saves.saving, "Save to Files did not open")
        #expect(saving.lastPathComponent == "clip.mp4")
        #expect(try Data(contentsOf: saving) == body)
        let asked = try #require(hub.sent("GET", "/api/v1/machines/example-node/file/download").first)
        #expect(asked.query["path"] == left.path)
        #expect(await store.all().isEmpty, "whole: off the queue, as the Files page does")

        saves.saved()
        #expect(saves.saving == nil)
        #expect(!FileManager.default.fileExists(atPath: saving.path))
    }

    @Test func aFileThatIsGoneLeavesTheQueue() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/machines/example-node/file/download") { _ in
            throw APIError(status: 404, message: "not found", fields: ["code": "not_found"])
        }
        let model = AppModel()
        model.apiForTests = hub.client
        let store = SaveQueueStore(file: file)
        await store.add(entry("gone.mp4"))

        let saves = SavedDownloads(store: store)
        await saves.resume(model)
        #expect(saves.saving == nil)
        #expect(await store.all().isEmpty, "a file that is gone is not tried again at every launch")
        #expect(model.toast?.style == .error)
    }
}
