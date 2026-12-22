import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Switching models in the effort capsule (#3119, the web's #2434): which sessions offer it, when it waits, and what goes to the hub.
struct ModelSwitchTests {
    private func session(_ extra: String = "", state: String = "idle") throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"s1","status":"idle","state":"\#(state)","pane_id":"p1"\#(extra)}"#.utf8))
    }

    @Test func onlyClaudeCodeInAPane() throws {
        #expect(SessionModes.switchesModel(try session()))
        #expect(SessionModes.switchesModel(try session(#","agent":"claude""#)))
        #expect(!SessionModes.switchesModel(try session(#","agent":"codex""#)))
        #expect(!SessionModes.switchesModel(try session(#","agent":"traex""#)))
        #expect(!SessionModes.switchesModel(try session(#","assistant":true"#)))
        let noPane = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"box","session_id":"s1","status":"idle","state":"idle"}"#.utf8))
        #expect(!SessionModes.switchesModel(noPane))
        #expect(!SessionModes.switchesModel(nil))
    }

    /// A runtime's session switches where its node takes a model (#6294); its menus wait for its launcher's list, as Claude
    /// Code's fixed aliases are not its words. Claude Code in a pane keeps the aliases until its list is read.
    @Test func aRuntimeSwitchesWhereItsNodeSaysSoFromItsLaunchersList() throws {
        let runtime = { (caps: String) in
            try JSON.decoder.decode(Session.self, from: Data(
                #"{"machine_id":"box","session_id":"s1","status":"idle","state":"idle","source_kind":"runtime","agent":"codex","capabilities":{"read":true,"send":true\#(caps)}}"#.utf8))
        }
        let list = [AgentModel(id: "gpt-6", name: "GPT-6")]
        #expect(SessionModes.switchesModel(try runtime(#","model":true"#)))
        #expect(!SessionModes.switchesModel(try runtime(#","model":false"#)))
        #expect(!SessionModes.switchesModel(try runtime("")))
        #expect(!SessionModes.offersModels(try runtime(#","model":true"#), list: nil))
        #expect(SessionModes.offersModels(try runtime(#","model":true"#), list: list))
        #expect(!SessionModes.offersModels(try runtime(#","model":false"#), list: list))
        #expect(SessionModes.offersModels(try session(), list: nil))
        #expect(SessionModes.offersModels(try session(), list: list))
    }

    @Test func waitsWhileItWorksOrAsks() throws {
        #expect(SessionModes.modelBusy(try session()) == nil)
        #expect(SessionModes.modelBusy(try session(state: "unread")) == nil)
        #expect(SessionModes.modelBusy(try session(state: "working")) != nil)
        #expect(SessionModes.modelBusy(try session(state: "needs_you")) != nil)
        #expect(SessionModes.modelBusy(try session(state: "offline")) != nil)
    }

    /// An Antigravity conversation on a node that keeps a model picked while it works (#38346, `capabilities.model_queue`).
    private func queuing(state: String = "working", caps: String = #","model_queue":true"#, _ extra: String = "") throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"s1","status":"idle","state":"\#(state)","source_kind":"runtime","agent":"agy","launcher":"agy","model":"gemini-4-neon-high","capabilities":{"read":true,"send":true,"modes":true,"model":true\#(caps)}\#(extra)}"#.utf8))
    }

    private let variants = [AgentModel(id: "gemini-4-neon-low", name: "Gemini 4 Neon (Low)"),
                            AgentModel(id: "gemini-4-neon-high", name: "Gemini 4 Neon (High)"),
                            AgentModel(id: "gemini-4-neon-xhigh", name: "Gemini 4 Neon (XHigh)")]

    /// Where the node keeps the pick, the model rows stay open while it works or asks, and the pick waits for the turn to
    /// end; at rest, or from a node that does not say so, picks apply as before (and wait for the turn there, as before).
    @MainActor @Test func aPickWaitsForTheTurnWhereTheNodeKeepsIt() throws {
        for state in ["working", "needs_you"] {
            #expect(SessionModes.modelBusy(try queuing(state: state)) == nil)
            #expect(SessionModes.queuesModelNow(try queuing(state: state)))
            #expect(SessionModes.queuedPick(try queuing(state: state), model: "gemini-4-neon-xhigh", list: variants)
                    == .queue(model: "gemini-4-neon-xhigh", effort: nil))
        }
        #expect(SessionModes.modelBusy(try queuing(caps: "")) != nil)
        #expect(SessionModes.queuedPick(try queuing(caps: ""), model: "gemini-4-neon-xhigh", list: variants) == nil)
        #expect(SessionModes.queuedPick(try queuing(caps: #","model_queue":false"#), model: "gemini-4-neon-xhigh", list: variants) == nil)
        #expect(SessionModes.queuedPick(try queuing(state: "idle"), model: "gemini-4-neon-xhigh", list: variants) == nil)
        #expect(SessionModes.queuedPick(nil, model: "gemini-4-neon-xhigh", list: variants) == nil)
        // an Antigravity model carries its effort in its ID; Claude Code's pick takes the effort to run it with, never an empty one
        #expect(SessionModes.queuedPick(try queuing(), model: "gemini-4-neon-low", effort: "high", list: variants) == .queue(model: "gemini-4-neon-low", effort: nil))
        let claude = try session(#","agent":"claude","model":"claude-opus-5-5","capabilities":{"read":true,"send":true,"modes":true,"model_queue":true}"#, state: "working")
        #expect(SessionModes.queuedPick(claude, model: "sonnet", effort: "high", list: nil) == .queue(model: "sonnet", effort: "high"))
        #expect(SessionModes.queuedPick(claude, model: "sonnet", effort: "", list: nil) == .queue(model: "sonnet", effort: nil))
    }

    /// An engine switch that waits for the next message does not stop a pick from waiting for the turn (the switch is
    /// dropped first, `AppModel.applyQueuedPick`): a plain model request would be refused while the Agent works.
    @MainActor @Test func aPickWaitsEvenWhileAnEngineSwitchWaits() throws {
        let s = try queuing(#","pending_switch":{"launcher":"cx","agent":"codex","at":"2026-12-22T03:00:00Z"}"#)
        #expect(s.pendingSwitch != nil)
        #expect(SessionModes.queuedPick(s, model: "gemini-4-neon-xhigh", list: variants) == .queue(model: "gemini-4-neon-xhigh", effort: nil))
        #expect(SessionModes.queuedPick(s, model: "gemini-4-neon-high", list: variants) == .keep)
    }

    /// The model it runs drops a pick that waits (or failed); the pick that waits already sends nothing; another replaces it.
    @MainActor @Test func theRunningModelDropsTheWaitingPick() throws {
        let waiting = try queuing(#","pending_model":{"model":"gemini-4-neon-xhigh","at":"2026-12-22T03:00:00Z"}"#)
        #expect(SessionModes.queuedPick(try queuing(), model: "gemini-4-neon-high", list: variants) == .keep)
        #expect(SessionModes.queuedPick(waiting, model: "gemini-4-neon-high", list: variants) == .cancel)
        #expect(SessionModes.queuedPick(waiting, model: "gemini-4-neon-xhigh", list: variants) == .keep)
        #expect(SessionModes.queuedPick(waiting, model: "gemini-4-neon-low", list: variants) == .queue(model: "gemini-4-neon-low", effort: nil))
        let failed = try queuing(#","pending_model":{"model":"gemini-4-neon-xhigh","at":"2026-12-22T03:00:00Z","error":"not offered"}"#)
        #expect(SessionModes.queuedPick(failed, model: "gemini-4-neon-xhigh", list: variants) == .queue(model: "gemini-4-neon-xhigh", effort: nil))
        #expect(SessionModes.queuedPick(failed, model: "gemini-4-neon-high", list: variants) == .cancel)
    }

    /// On Antigravity an effort is its model's variant: picked while it works, the variant waits like a model.
    @MainActor @Test func anAntigravityEffortWaitsAsItsVariant() throws {
        #expect(SessionModes.queuedEffortPick(try queuing(), effort: "xhigh", list: variants) == .queue(model: "gemini-4-neon-xhigh", effort: nil))
        #expect(SessionModes.queuedEffortPick(try queuing(), effort: "high", list: variants) == .keep)
        let waiting = try queuing(#","pending_model":{"model":"gemini-4-neon-xhigh","at":"2026-12-22T03:00:00Z"}"#)
        #expect(SessionModes.queuedEffortPick(waiting, effort: "high", list: variants) == .cancel)
        #expect(SessionModes.queuedEffortPick(try queuing(state: "idle"), effort: "xhigh", list: variants) == nil)
        #expect(SessionModes.queuedEffortPick(try queuing(caps: ""), effort: "xhigh", list: variants) == nil)
        // Claude Code keeps its own effort queue (`queue_effort`)
        let claude = try session(#","agent":"claude","capabilities":{"read":true,"send":true,"modes":true,"model_queue":true}"#, state: "working")
        #expect(SessionModes.queuedEffortPick(claude, effort: "high", list: nil) == nil)
    }

    /// The menu names the pick that waits by its list name, and a failed one with the model it still runs.
    @Test func theMenuSaysWhatWaits() throws {
        #expect(SessionModes.queuedNote(try queuing(), list: variants) == nil)
        let waiting = try queuing(#","pending_model":{"model":"gemini-4-neon-xhigh","effort":"","at":"2026-12-22T03:00:00Z"}"#)
        #expect(SessionModes.queuedNote(waiting, list: variants) == String(localized: "After this reply: \("Gemini 4 Neon (XHigh)")"))
        let failed = try queuing(#","pending_model":{"model":"gemini-4-neon-xhigh","at":"2026-12-22T03:00:00Z","error":"not offered"}"#)
        #expect(SessionModes.queuedNote(failed, list: variants)
                == String(localized: "Couldn't switch to \("Gemini 4 Neon (XHigh)"); still using \("Gemini 4 Neon (High)")"))
    }

    /// The clock marks the model row and the effort that wait, never the ones that run, nor a failed pick.
    @MainActor @Test func theRowsThatWaitAreMarked() throws {
        let at = #""at":"2026-12-22T03:00:00Z""#
        let list = variants + [AgentModel(id: "claude-sonnet-5-5", name: "Claude Sonnet 5.5")]
        let other = try queuing(#","pending_model":{"model":"claude-sonnet-5-5",\#(at)}"#)
        #expect(SessionModes.waitingModelID(other, list: list) == "claude-sonnet-5-5")
        #expect(SessionModes.waitingEffort(other) == nil)
        let variant = try queuing(#","pending_model":{"model":"gemini-4-neon-xhigh",\#(at)}"#)
        #expect(SessionModes.waitingModelID(variant, list: variants) == "gemini-4-neon-xhigh")
        #expect(SessionModes.waitingEffort(variant) == "xhigh")
        #expect(SessionModes.waitingModelID(try queuing(), list: variants) == nil)
        let failed = try queuing(#","pending_model":{"model":"gemini-4-neon-xhigh",\#(at),"error":"not offered"}"#)
        #expect(SessionModes.waitingModelID(failed, list: variants) == nil)
        #expect(SessionModes.waitingEffort(failed) == nil)
        // Claude Code: the effort picked with the model, unless it is the one that runs
        let claude = { (effort: String) in
            try self.session(#","agent":"claude","model":"claude-opus-5-5","effort":"high","capabilities":{"read":true,"send":true,"modes":true,"model_queue":true},"pending_model":{"model":"sonnet","effort":"\#(effort)",\#(at)}"#, state: "working")
        }
        #expect(SessionModes.waitingEffort(try claude("low")) == "low")
        #expect(SessionModes.waitingEffort(try claude("high")) == nil)
    }

    /// `pending_model` and `capabilities.model_queue` decode; an odd pending pick never drops the session.
    @Test func decodesTheWaitingPick() throws {
        let s = try queuing(#","pending_model":{"model":"gemini-4-neon-xhigh","effort":"xhigh","at":"2026-12-22T03:00:00Z","error":""}"#)
        #expect(s.capabilities?.modelQueue == true)
        #expect(s.pendingModel == QueuedModel(model: "gemini-4-neon-xhigh", effort: "xhigh"))
        #expect(s.pendingModel?.error == nil)
        #expect(try queuing(caps: "").capabilities?.modelQueue == nil)
        #expect(try queuing(#","pending_model":5"#).pendingModel == nil)
        #expect(try queuing(#","pending_model":{"model":""}"#).pendingModel == nil)
        let pick = QueuedModel(model: "gemini-4-neon-xhigh", effort: "xhigh", error: "not offered")
        #expect(try JSON.decoder.decode(QueuedModel.self, from: JSONEncoder().encode(pick)) == pick)
    }

    /// What goes to the hub (docs/protocol/protocol.md "Queuing a model change") and how its answer reads.
    @Test func theQueueRequestAndItsAnswer() throws {
        func body(_ b: APIClient.ModesBody) throws -> String {
            let e = JSONEncoder()
            e.outputFormatting = .sortedKeys
            return String(decoding: try e.encode(b), as: UTF8.self)
        }
        #expect(try body(.init(permissionMode: nil, effort: nil, model: "gemini-4-neon-xhigh", queue: true)) == #"{"model":"gemini-4-neon-xhigh","queue":true}"#)
        #expect(try body(.init(permissionMode: nil, effort: nil, cancelQueuedModel: true)) == #"{"cancel_queued_model":true}"#)
        #expect(APIClient.queuedModelAnswer(Data(#"{"ok":true,"queued":true}"#.utf8)) == .queued)
        #expect(APIClient.queuedModelAnswer(Data(#"{"ok":true,"cancelled":true}"#.utf8)) == .cancelled)
        #expect(APIClient.queuedModelAnswer(Data(#"{"ok":true,"applied":true}"#.utf8)) == .applied)
        #expect(APIClient.queuedModelAnswer(Data(#"{"ok":true}"#.utf8)) == .applied)
        #expect(APIClient.queuedModelAnswer(Data()) == .applied)
    }

    @MainActor @Test func thePickItRunsSendsNothing() {
        #expect(SessionModes.modelPatch("opus", current: "claude-opus-5-5-20260101") == nil)
        #expect(SessionModes.modelPatch("sonnet", current: "claude-opus-5-5-20260101") == "sonnet")
        #expect(SessionModes.modelPatch("default", current: nil) == nil)
        #expect(SessionModes.modelPatch("haiku", current: nil) == "haiku")
    }

    /// A session running a typed model (#1644) is not on Default: picking Default switches back.
    @MainActor @Test func defaultSwitchesBackFromATypedModel() {
        #expect(SessionModes.modelPatch("default", current: "vendor/model-x") == "default")
        #expect(SessionModes.modelPatch("default", current: "~vendor/model-latest[1m]") == "default")
        #expect(SessionModes.modelPatch("opus", current: "vendor/model-x") == "opus")
    }

    /// What the menus tick: an alias for Claude's tiers, Default while nothing is known, the ID itself otherwise.
    @MainActor @Test func aTypedModelTicksNoAlias() {
        #expect(PromptItems.runningModelID(nil) == "default")
        #expect(PromptItems.runningModelID("") == "default")
        #expect(PromptItems.runningModelID("<synthetic>") == "default")
        #expect(PromptItems.runningModelID("claude-opus-5-5-20260101") == "opus")
        #expect(PromptItems.runningModelID("Sonnet") == "sonnet")
        #expect(PromptItems.runningModelID("vendor/model-x") == "vendor/model-x")
        #expect(PromptItems.unlistedModel("claude-haiku-4-5") == nil)
        #expect(PromptItems.unlistedModel(nil) == nil)
        #expect(PromptItems.unlistedModel("~vendor/model-latest[1m]") == "~vendor/model-latest[1m]")
        // The model it runs is a row of its own, by its ID, the one ticked.
        #expect(PromptItems.runningModels("vendor/model-x").map(\.id) == PromptItems.claudeModels.map(\.id) + ["vendor/model-x"])
        #expect(PromptItems.runningModels("vendor/model-x").last?.name == "vendor/model-x")
        #expect(PromptItems.runningModels(nil).map(\.id) == PromptItems.claudeModels.map(\.id))
        let menu = PromptItems.composerModels(running: "vendor/model-x").map(\.id)
        #expect(menu == PromptItems.claudeModels.map(\.id) + ["vendor/model-x", PromptItems.otherModel.id])
        #expect(PromptItems.composerModels(running: "claude-opus-5-5").map(\.id) == PromptItems.claudeModels.map(\.id) + [PromptItems.otherModel.id])
    }

    @Test func modesCarryTheModelAlone() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/sessions/box/s1/modes", json: #"{"ok":true}"#)
        let key = SessionKey(machineID: "box", sessionID: "s1")
        try await hub.client.setModes(key, model: "sonnet")
        try await hub.client.setModes(key, effort: "high")
        let sent = hub.sent("POST", "/api/v1/sessions/box/s1/modes")
        #expect(sent.count == 2)
        let a = try #require(sent.first?.body), b = try #require(sent.last?.body)
        let first = try #require(try JSONSerialization.jsonObject(with: a) as? [String: String])
        #expect(first == ["model": "sonnet"])
        let second = try #require(try JSONSerialization.jsonObject(with: b) as? [String: String])
        #expect(second == ["effort": "high"]) // an older caller's body is unchanged
    }

    @Test func busyEffortReturnsThePendingChoice() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/sessions/box/s1/modes", json: #"{"ok":true,"pending_effort":"high"}"#)
        let key = SessionKey(machineID: "box", sessionID: "s1")
        #expect(try await hub.client.setModes(key, effort: "high", queueEffort: true) == "high")
        let body = try #require(hub.sent("POST", "/api/v1/sessions/box/s1/modes").first?.body)
        #expect((try JSONSerialization.jsonObject(with: body) as? [String: Any])?["queue_effort"] as? Bool == true)
        let row = try session(#","effort":"low","pending_effort":"high","effort_change_failed":true"#)
        #expect(row.effort == "low")
        #expect(row.pendingEffort == "high")
        #expect(row.effortChangeFailed == true)
    }

    @MainActor @Test func summaryConfirmationWinsOverCachedEffort() throws {
        let pending = try session(#","effort":"low","pending_effort":"high""#)
        let confirmed = try session(#","effort":"high","waiting":false"#)
        let merged = confirmed.preservingDetails(from: pending)
        #expect(merged.effort == "high")
        #expect(merged.pendingEffort == nil)
    }

    @MainActor @Test func followUpsWaitForConfirmationAndGoInOrder() async throws {
        let hub = FakeHub()
        let path = "/api/v1/sessions/box/s1"
        hub.on("POST", path + "/modes", json: #"{"ok":true,"pending_effort":"high"}"#)
        hub.on("POST", path + "/messages", json: #"{"ok":true}"#)
        let app = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        app.forgetRestoredForTests()
        app.apiForTests = hub.client
        app.linksUpForTests = true
        let row = try session(#","effort":"low","agent":"claude""#, state: "working")
        let key = row.key
        app.applySessions([key.machineRef: [row]])

        #expect(await app.setModes(key, effort: "high"))
        #expect(app.latest(key)?.effort == "low")
        #expect(app.latest(key)?.pendingEffort == "high")
        #expect(app.sendNow(key, text: "first"))
        #expect(app.sendNow(key, text: "second"))
        #expect(app.chat(key).pending.map(\.state) == [.waiting, .waiting])
        #expect(hub.sent("POST", path + "/messages").isEmpty)

        var confirmed = row
        confirmed.effort = "high"
        app.applySessions([key.machineRef: [confirmed]])
        for _ in 0..<300 where app.chat(key).pending.contains(where: { $0.state != .sent }) {
            try await Task.sleep(for: .milliseconds(10))
        }
        let texts = try hub.sent("POST", path + "/messages").map { request in
            let body = try #require(request.body)
            return (try JSONSerialization.jsonObject(with: body) as? [String: Any])?["text"] as? String
        }
        #expect(texts == ["first", "second"])
        #expect(app.chat(key).pending.map(\.state) == [.sent, .sent])
    }

    @MainActor @Test func earlyRefusalKeepsItsIDUntilEffortIsConfirmed() async throws {
        let hub = FakeHub()
        let path = "/api/v1/sessions/box/s1/messages"
        hub.on("POST", path) { _ in
            throw APIError(status: 409, message: "Thinking effort is changing", fields: [
                "code": "effort_change_pending", "delivered": "none", "effort": "high",
            ])
        }
        let app = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        app.forgetRestoredForTests()
        app.apiForTests = hub.client
        app.linksUpForTests = true
        var row = try session(#","effort":"low","agent":"claude""#)
        let key = row.key
        app.applySessions([key.machineRef: [row]])

        #expect(app.sendNow(key, text: "follow-up"))
        let originalID = try #require(app.chat(key).pending.first?.id)
        for _ in 0..<300 where app.chat(key).pending.first?.state == .sending {
            try await Task.sleep(for: .milliseconds(10))
        }
        app.flushOutbox()
        for _ in 0..<300 where app.flushingOutbox.contains(key.group) {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(app.chat(key).pending.first?.state == .waiting)
        #expect(app.chat(key).pending.first?.refused == true)
        app.flushOutbox()
        for _ in 0..<300 where app.flushingOutbox.contains(key.group) {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(app.chat(key).pending.first?.id == originalID)
        #expect(hub.sent("POST", path).count == 1)

        hub.on("POST", path, json: #"{"ok":true}"#)
        row.effort = "high"
        app.applySessions([key.machineRef: [row]])
        for _ in 0..<300 where app.chat(key).pending.first?.state != .sent {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(hub.sent("POST", path).count == 2)
        #expect(app.chat(key).pending.first?.state == .sent)
        #expect(app.chat(key).pending.first?.id != originalID)
    }

    @MainActor @Test func keepingCurrentEffortAfterALostChangeRequeuesFailedFollowUpsInOrder() async throws {
        let hub = FakeHub()
        let path = "/api/v1/sessions/box/s1/messages"
        hub.on("POST", path, json: #"{"ok":true}"#)
        let app = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        app.forgetRestoredForTests()
        app.apiForTests = hub.client
        app.linksUpForTests = true
        let row = try session(#","effort":"low","agent":"claude""#)
        let key = row.key
        app.applySessions([key.machineRef: [row]])

        var first = PendingMessage(text: "first", images: [], state: .failed)
        first.requiredEffort = "high"
        first.failure = "missing confirmation"
        first.stalledSince = .distantPast
        first.refused = true
        var second = PendingMessage(text: "second", images: [], state: .failed)
        second.requiredEffort = "low"
        var uncertain = PendingMessage(text: "check the receipt", images: [], state: .failed)
        uncertain.requiredEffort = "high"
        uncertain.mayHaveArrived = true
        let store = app.chat(key)
        store.pending = [first, second, uncertain]

        #expect(app.canKeepOutboxEffort(key, effort: "low"))
        await app.keepCurrentEffort(key, effort: "low")
        #expect(store.pending.map(\.requiredEffort) == ["low", "low", "high"])
        #expect(store.pending.map(\.state) == [.waiting, .waiting, .failed])
        #expect(store.pending.map(\.id) == [first.id, second.id, uncertain.id])
        #expect(store.pending[0].failure == nil)
        #expect(store.pending[0].stalledSince == nil)
        #expect(!app.canKeepOutboxEffort(key, effort: "low"))

        for _ in 0..<300 where store.pending.prefix(2).contains(where: { $0.state != .sent }) {
            try await Task.sleep(for: .milliseconds(10))
        }
        let texts = try hub.sent("POST", path).map { request in
            let body = try #require(request.body)
            return (try JSONSerialization.jsonObject(with: body) as? [String: Any])?["text"] as? String
        }
        #expect(texts == ["first", "second"])
        #expect(store.pending.map(\.state) == [.sent, .sent, .failed])
        #expect(store.pending[0].id != first.id)
        #expect(store.pending[1].id == second.id)
        #expect(store.pending[2] == uncertain)
    }

    @MainActor @Test func retryAfterALostChangeUsesTheCurrentEffort() async throws {
        let hub = FakeHub()
        let path = "/api/v1/sessions/box/s1/messages"
        hub.on("POST", path, json: #"{"ok":true}"#)
        let app = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        app.forgetRestoredForTests()
        app.apiForTests = hub.client
        app.linksUpForTests = false
        let row = try session(#","effort":"low","agent":"claude""#)
        let key = row.key
        app.applySessions([key.machineRef: [row]])

        var failed = PendingMessage(text: "follow-up", images: [], state: .failed)
        failed.requiredEffort = "high"
        failed.refused = true
        let store = app.chat(key)
        store.pending = [failed]
        app.retry(key, failed)

        for _ in 0..<300 where store.pending.first?.state == .sending {
            try await Task.sleep(for: .milliseconds(10))
        }
        try #require(store.pending.first?.state == .waiting)
        #expect(hub.sent("POST", path).isEmpty)
        app.linksUpForTests = true
        app.flushOutbox()
        for _ in 0..<300 where store.pending.first?.state != .sent {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(hub.sent("POST", path).count == 1)
        #expect(store.pending.first?.state == .sent)
        #expect(store.pending.first?.requiredEffort == nil)
        #expect(store.pending.first?.id != failed.id)
    }

    /// "Other Model…" (#1644): a typed ID goes through …/modes like a listed one; the list it comes with is the
    /// session's launcher's.
    @Test func aTypedModelGoesThroughModes() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/sessions/box/s1/modes", json: #"{"ok":true}"#)
        try await hub.client.setModes(SessionKey(machineID: "box", sessionID: "s1"), model: "~vendor/model-latest[1m]")
        let body = try #require(hub.sent("POST", "/api/v1/sessions/box/s1/modes").first?.body)
        #expect(try JSONSerialization.jsonObject(with: body) as? [String: String] == ["model": "~vendor/model-latest[1m]"])
        #expect(SessionModes.launcher(try session()) == "claude")
        #expect(SessionModes.launcher(try session(#","launcher":"cc_gateway""#)) == "cc_gateway")
        #expect(SessionModes.launcher(try session(#","agent":"codex","codex_route":"terminal""#)) == "codex")
        #expect(SessionModes.launcher(try session(#","agent":"codex","codex_route":"terminal","launcher":"gateway""#)) == "gateway")
        #expect(SessionModes.launcher(try session(#","agent":"codex","space_kind":"codex_app""#)) == "codex-app")
    }

    /// The composer menus that type `/model` (the shell's, BeautifulUI's): "Other Model…" opens the field instead (its
    /// ID goes through …/modes, never as a message), the running model does nothing, another row is typed.
    @MainActor @Test func theComposerMenuOffersOtherModelAsAnAction() {
        #expect(!PromptItems.claudeModels.contains { $0.id == PromptItems.otherModel.id })
        #expect(PromptItems.modelPick(PromptItems.otherModel.id, running: "claude-opus-5-5") == .typeID)
        #expect(PromptItems.modelPick(PromptItems.otherModel.id, running: "vendor/model-x") == .typeID)
        #expect(PromptItems.modelPick("opus", running: "claude-opus-5-5") == .keep)
        #expect(PromptItems.modelPick("sonnet", running: "claude-opus-5-5") == .send("/model sonnet"))
        #expect(PromptItems.modelPick("default", running: nil) == .keep)
        #expect(PromptItems.modelPick("default", running: "vendor/model-x") == .send("/model default"))
        #expect(PromptItems.modelPick("vendor/model-x", running: "vendor/model-x") == .keep)
    }
}
