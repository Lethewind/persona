import CryptoKit
import Foundation
import Security
import Testing
import UserNotifications
@testable import Persona
import PersonaWire

/// Several hubs on one device (docs/protocol/multi-hub.md): keys, grouping, routes, events, the merged Live Activity, the push
/// keys. The default group's keys and JSON must stay byte for byte what they were before several hubs.
struct MultiHubTests {
    // MARK: Keys

    @Test func defaultGroupKeysAreWhatTheyWere() throws {
        let k = SessionKey(machineID: "mac", sessionID: "s1")
        #expect(k.path == "mac/s1")
        #expect(String(decoding: try JSONEncoder().encode(k), as: UTF8.self).contains("hubGroup") == false)
        // What an older build wrote decodes into the default group.
        let old = try JSONDecoder().decode(SessionKey.self, from: Data(#"{"machineID":"mac","sessionID":"s1"}"#.utf8))
        #expect(old == k && old.group.isEmpty)
        #expect(MachineRef(id: "mac").path == "mac")
        var s = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"mac","session_id":"s1"}"#.utf8))
        #expect(s.id == "mac/s1" && s.key == k)
        s.group = ""
        #expect(s.hubGroup == nil) // "" is no group in the JSON
    }

    @Test func anotherGroupsKeysCarryIt() throws {
        let k = SessionKey(group: "g1", machineID: "mac", sessionID: "s1")
        #expect(k.path == "g1|mac/s1")
        #expect(SessionKey(path: "g1|mac/s1") == k)
        #expect(SessionKey(path: "mac/s1") == SessionKey(machineID: "mac", sessionID: "s1"))
        #expect(SessionKey(path: "mac") == nil)
        // A session id with a "|" in it is still the default group's.
        #expect(SessionKey(path: "mac/a|b")?.group == "")
        #expect(try JSONDecoder().decode(SessionKey.self, from: JSONEncoder().encode(k)) == k)
        #expect(k != SessionKey(machineID: "mac", sessionID: "s1"))
        #expect(MachineRef(path: "g1|mac") == MachineRef(group: "g1", id: "mac"))
        var ix = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix1","machine_id":"mac","session_id":"s1","kind":"question"}"#.utf8))
        #expect(ix.uid == "ix1")
        ix.group = "g1"
        #expect(ix.uid == "g1|ix1" && ix.sessionKey == k && ix.id == "ix1")
    }

    @Test func machinesDecodeTheMeshFields() throws {
        let json = #"{"id":"macbook","name":"MacBook","kind":"ssh","online":true,"hub_id":"hub-c","hub_name":"公司 2","machine_uid":"u1","route":{"via":"peer","hops":1,"rtt_ms":24}}"#
        var m = try JSON.decoder.decode(Machine.self, from: Data(json.utf8))
        #expect(m.hubID == "hub-c" && m.hubName == "公司 2" && m.machineUID == "u1")
        #expect(m.route == MachineHubRoute(via: "peer", hops: 1, rttMS: 24))
        #expect(m.title == "MacBook") // one group: just the name
        m.groupLabel = "公司"
        #expect(m.title == "MacBook · 公司")
        // A route of an unexpected shape is no route, not a lost machine.
        let odd = try JSON.decoder.decode(Machine.self, from: Data(#"{"id":"x","name":"x","kind":"ssh","online":false,"route":"peer"}"#.utf8))
        #expect(odd.route == nil)
    }

    // MARK: Grouping

    private static func hub(_ id: String, group: String, hubID: String?, mesh: [String] = [], url: String? = nil) -> PairedHub {
        PairedHub(id: id, config: ServerConfig(url: URL(string: url ?? "http://\(id).example.com")!, token: "t-\(id)"), group: group,
                  hubID: hubID, mesh: mesh.isEmpty ? nil : mesh.map { MeshHub(hubID: $0) })
    }

    @Test func onlyTheFirstPairingTakesTheDefaultID() {
        var r = HubRegistry()
        #expect(r.newGroupID() == "")
        r.hubs = [Self.hub("a", group: "", hubID: "A")]
        let next = r.newGroupID()
        #expect(!next.isEmpty && !next.contains("|") && !next.contains("/"))
        // The default group gone, the others stay and no new group becomes the default one.
        r.hubs = [Self.hub("b", group: "g1", hubID: "B")]
        #expect(!r.newGroupID().isEmpty)
    }

    @Test func hubsThatListEachOtherMergeIntoTheEarliestGroup() {
        let r = HubRegistry(hubs: [Self.hub("a", group: "", hubID: "A"),
                                   Self.hub("b", group: "g1", hubID: "B", mesh: ["B", "C"]),
                                   Self.hub("c", group: "g2", hubID: "C")],
                            groupNames: ["g2": "旧名字"])
        let out = HubGrouping.regroup(r)
        #expect(out.hubs.map(\.group) == ["", "g1", "g1"])
        #expect(out.groups == ["", "g1"])
        #expect(out.groupNames.isEmpty) // the merged-away group's name goes with it
    }

    @Test func oneSidedListingIsEnoughAndChainsJoin() {
        // A lists B, C lists B: one group (connected through B).
        let r = HubRegistry(hubs: [Self.hub("a", group: "", hubID: "A", mesh: ["B"]),
                                   Self.hub("b", group: "g1", hubID: "B"),
                                   Self.hub("c", group: "g2", hubID: "C", mesh: ["B"])])
        #expect(HubGrouping.regroup(r).hubs.map(\.group) == ["", "", ""])
    }

    @Test func aSplitKeepsTheIDWithTheEarliestHub() {
        // B and C were one group; C no longer lists B, and B no longer lists C.
        let r = HubRegistry(hubs: [Self.hub("b", group: "g1", hubID: "B"), Self.hub("c", group: "g1", hubID: "C")])
        let out = HubGrouping.regroup(r)
        #expect(out.hubs[0].group == "g1")
        #expect(out.hubs[1].group != "g1" && !out.hubs[1].group.isEmpty)
        // Stable: grouping again changes nothing.
        #expect(HubGrouping.regroup(out) == out)
    }

    @Test func theSameHubPairedTwiceIsOneGroup() {
        let r = HubRegistry(hubs: [Self.hub("a", group: "", hubID: "A"), Self.hub("a2", group: "g1", hubID: "A")])
        #expect(HubGrouping.regroup(r).hubs.map(\.group) == ["", ""])
    }

    @Test func unknownHubsStayApart() {
        let r = HubRegistry(hubs: [Self.hub("a", group: "", hubID: nil, mesh: ["B"]), Self.hub("b", group: "g1", hubID: nil)])
        #expect(HubGrouping.regroup(r).hubs.map(\.group) == ["", "g1"])
    }

    @Test func groupNamesAndLookups() {
        var r = HubRegistry(hubs: [Self.hub("a", group: "", hubID: "A"), Self.hub("b", group: "g1", hubID: "B", mesh: ["B", "Z"])])
        r.hubs[1].hubName = "公司"
        #expect(r.name("g1") == "公司")
        #expect(r.name("") == "a.example.com") // no hub_name yet: its host
        r.groupNames["g1"] = "工作"
        #expect(r.name("g1") == "工作")
        #expect(r.group(hubID: "Z") == "g1") // listed in a paired hub's mesh: that group
        #expect(r.group(hubID: "nope") == nil)
        #expect(r.primary("g1")?.id == "b")
    }

    // MARK: Routes

    /// Only the second synthetic hub owns this chat. Neither group has sent a first session frame at launch.
    @MainActor private func coldChat() throws -> (AppModel, Session) {
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "cold-chat-" + UUID().uuidString))
        model.linkHooksForTests = (transport: try #require(FakeHub().client.transport), socket: { SyncSocket() })
        model.registry = HubRegistry(hubs: [Self.hub("a", group: "", hubID: "A", url: "http://127.0.0.1:1"),
                                           Self.hub("b", group: "g1", hubID: "B", url: "http://127.0.0.1:2")])
        model.buildLinks()
        var row = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"mac","session_id":"s1","title":"Owning hub's chat"}"#.utf8))
        row.group = "g1"
        return (model, row)
    }

    @MainActor @Test(arguments: [false, true])
    func coldUnqualifiedChatFollowsItsOwningHub(frameBeforeAppearance: Bool) throws {
        let (model, row) = try coldChat()
        model.openExternal(path: "mac/s1", latestAnswer: true)
        let first = try #require(model.openChat)
        #expect(first.group.isEmpty)
        model.openChat = nil // the navigation stack took the request
        let page = UUID()
        if !frameBeforeAppearance { model.show(first, by: page) }
        model.applySessions([row.machineRef: [row]])
        if frameBeforeAppearance { model.show(first, by: page) }
        #expect(model.openChat == row.key)
        #expect(model.latestAnswerFor == row.key)
        #expect(model.openChat.flatMap(model.session)?.title == row.title)
    }

    @MainActor @Test func delayedChatDoesNotOverrideAnExplicitGroupOrReopenAfterBack() throws {
        let (model, row) = try coldChat()
        model.openExternal(path: "|mac/s1") // an explicit default group, even though the other hub lists the same ID
        let first = try #require(model.openChat)
        model.applySessions([row.machineRef: [row]])
        #expect(model.openChat == first)

        model.applySessions([row.machineRef: []])
        model.openExternal(path: "mac/s1")
        model.openChat = nil
        let page = UUID()
        model.show(first, by: page)
        model.hide(by: page)
        model.applySessions([row.machineRef: [row]])
        #expect(model.openChat == nil)
    }

    @MainActor @Test func aNewerChatWinsWhileTheOldLinksRowIsInFlight() throws {
        let (model, row) = try coldChat()
        model.openExternal(path: "mac/s1")
        let newer = SessionKey(machineID: "mac", sessionID: "other")
        model.open(newer)
        model.applySessions([row.machineRef: [row]])
        #expect(model.openChat == newer)
    }

    /// Regression for multi-hub DeployRow (#22225): Redeploy on a machine belonging to a secondary hub group must call
    /// `model.api(machine.group)` rather than the default hub `model.api`.
    @MainActor @Test func deployRowTargetsOwningHubGroupNotDefaultHub() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "deploy-row-\(UUID().uuidString)")
        let defaultHub = FakeHub(url: "http://127.0.0.1:1")
        let workHub = FakeHub(url: "http://127.0.0.1:2")
        defaultHub.on("POST", "/api/v1/machines/node-work/deploy", json: #"{"ok":true}"#)
        workHub.on("POST", "/api/v1/machines/node-work/deploy", json: #"{"ok":true}"#)

        let model = AppModel(stateFolder: folder)
        model.registry = HubRegistry(hubs: [
            Self.hub("default", group: "", hubID: "H0", url: "http://127.0.0.1:1"),
            Self.hub("work", group: "g1", hubID: "H1", url: "http://127.0.0.1:2"),
        ])
        model.linkHooksForTests = (transport: try #require(defaultHub.client.transport), socket: { SyncSocket() })
        model.buildLinks()
        model.link("g1")?.transportForTests = workHub.client.transport

        var machine = try JSON.decoder.decode(Machine.self, from: Data(#"{"id":"node-work","name":"Work Mac","kind":"ssh","online":true}"#.utf8))
        machine.group = "g1"

        let dispatched = try await DeployRow.deploy(machine, in: model)
        #expect(dispatched)
        #expect(workHub.sent("POST", "/api/v1/machines/node-work/deploy").count == 1)
        #expect(defaultHub.sent("POST", "/api/v1/machines/node-work/deploy").isEmpty)

        // Unknown hub group returns false without falling back to the default hub.
        var orphan = machine
        orphan.group = "missing-group"
        let orphanDispatched = try await DeployRow.deploy(orphan, in: model)
        #expect(!orphanDispatched)
        #expect(defaultHub.sent("POST", "/api/v1/machines/node-work/deploy").isEmpty)
    }

    @Test func candidatesArePairedHubsThenTheMeshAddresses() {
        var b = Self.hub("b", group: "g1", hubID: "B", url: "http://127.0.0.1:18761")
        b.mesh = [MeshHub(hubID: "B", endpoints: ["http://127.0.0.1:18761"]),
                  MeshHub(hubID: "C", online: true, endpoints: ["http://127.0.0.1:18762", "ftp://x"]),
                  MeshHub(hubID: "D", online: false, endpoints: ["http://127.0.0.1:18763"])]
        let r = HubRegistry(hubs: [Self.hub("a", group: "", hubID: "A"), b])
        let c = HubRoute.candidates(r, group: "g1")
        #expect(c.map(\.config.url.absoluteString) == ["http://127.0.0.1:18761", "http://127.0.0.1:18762"])
        #expect(c.map(\.hub) == ["b", nil])
        #expect(c[1].config.token == "t-b") // credentials work on every hub of a group: the group's first
        #expect(HubRoute.candidates(r, group: "").count == 1)
    }

    @Test func pickTakesWhoAnswersAndFallsBackToTheFirst() async {
        let one = HubRoute.Candidate(config: ServerConfig(url: URL(string: "http://one.example.com")!, token: "t"), hub: "1")
        let two = HubRoute.Candidate(config: ServerConfig(url: URL(string: "http://two.example.com")!, token: "t"), hub: "2")
        let picked = await HubRoute.pick([one, two]) { $0.url.host() == "two.example.com" }
        #expect(picked == two)
        let none = await HubRoute.pick([one, two]) { _ in false }
        #expect(none == one)
        let asked = Counter()
        let alone = await HubRoute.pick([one]) { _ in asked.bump(); return false } // one place: no probe at all
        #expect(alone == one && asked.count == 0)
    }

    @Test func theCenterComesFirst() {
        // Paired hub b is a member; the center C is known only from b's mesh.
        var b = Self.hub("b", group: "g1", hubID: "B", url: "http://127.0.0.1:18761")
        b.mesh = [MeshHub(hubID: "B", endpoints: ["http://127.0.0.1:18761"]),
                  MeshHub(hubID: "C", online: true, endpoints: ["http://127.0.0.1:18762"], center: true)]
        let r = HubRegistry(hubs: [b])
        #expect(HubRoute.centerID(r, group: "g1") == "C")
        let c = HubRoute.candidates(r, group: "g1")
        #expect(c.map(\.config.url.absoluteString) == ["http://127.0.0.1:18762", "http://127.0.0.1:18761"])
        #expect(c.map(\.center) == [true, false])
        // The center paired here too: that one is the center candidate.
        var cHub = Self.hub("c", group: "g1", hubID: "C", url: "http://127.0.0.1:18762")
        cHub.mesh = b.mesh
        let both = HubRoute.candidates(HubRegistry(hubs: [b, cHub]), group: "g1")
        #expect(both.first?.hub == "c" && both.first?.center == true && both.filter(\.center).count == 1)
        // A group whose hellos name no center (hubs before the single center): the order of before, no center.
        var old = Self.hub("b", group: "g1", hubID: "B", url: "http://127.0.0.1:18761")
        old.mesh = [MeshHub(hubID: "B"), MeshHub(hubID: "D", endpoints: ["http://127.0.0.1:18763"])]
        let plain = HubRoute.candidates(HubRegistry(hubs: [old]), group: "g1")
        #expect(plain.map(\.hub) == ["b", nil] && !plain.contains(where: \.center))
    }

    @Test func anExplicitOrderKeepsCenterPriority() async {
        let member = HubRoute.Candidate(config: ServerConfig(url: URL(string: "http://member.example.com")!, token: "t"), hub: "m")
        let center = HubRoute.Candidate(config: ServerConfig(url: URL(string: "http://center.example.com")!, token: "t"),
                                        hub: nil, center: true, manualOrder: true)
        // The member answers first, the center a moment later, within the grace: the center.
        let slowCenter = await HubRoute.pick([center, member]) { config in
            if config.url.host() == "center.example.com" { try? await Task.sleep(for: .milliseconds(100)) }
            return true
        }
        #expect(slowCenter == center)
        // The center does not answer: the member, without waiting out the grace.
        let start = ContinuousClock.now
        let down = await HubRoute.pick([center, member], grace: .seconds(30)) { $0.url.host() == "member.example.com" }
        #expect(down == member)
        #expect(ContinuousClock.now - start < .seconds(5))
        // The center hangs: the member once the grace is over.
        let hanging = await HubRoute.pick([center, member], grace: .milliseconds(50)) { config in
            if config.url.host() == "center.example.com" { try? await Task.sleep(for: .seconds(10)); return true }
            return true
        }
        #expect(hanging == member)
        // Nobody answers: the center, for the socket's own retries.
        let none = await HubRoute.pick([center, member]) { _ in false }
        #expect(none == center)
    }

    @Test func helloMarksTheCenter() throws {
        let json = #"{"type":"hello","hub_id":"hub-b","mesh":{"hubs":[{"hub_id":"hub-a","center":true},{"hub_id":"hub-b","self":true}]}}"#
        guard case .hello(let h)? = ServerEvent.decode(Data(json.utf8)) else { Issue.record("no hello"); return }
        #expect(h.mesh?.map(\.center) == [true, nil])
    }

    // MARK: Events

    @Test func helloCarriesTheHubAndItsGroup() throws {
        let json = #"{"type":"hello","features":["tls"],"hub_id":"hub-b","hub_name":"公司","endpoints":[{"url":"http://x"}],"mesh":{"hubs":[{"hub_id":"hub-b","name":"公司","online":true,"self":true,"endpoints":["http://127.0.0.1:18761"]},{"hub_id":"hub-c","name":"公司 2"}]}}"#
        guard case .hello(let h)? = ServerEvent.decode(Data(json.utf8)) else { Issue.record("no hello"); return }
        #expect(h.features == ["tls"] && h.hubID == "hub-b" && h.hubName == "公司")
        #expect(h.mesh?.map(\.hubID) == ["hub-b", "hub-c"])
        #expect(h.mesh?.first?.isSelf == true)
        // An older hub's hello, and a mesh of another shape: still a hello.
        guard case .hello(let old)? = ServerEvent.decode(Data(#"{"type":"hello","features":[]}"#.utf8)) else { Issue.record("old"); return }
        #expect(old.mesh == nil && old.hubID == nil)
        guard case .hello(let odd)? = ServerEvent.decode(Data(#"{"type":"hello","mesh":"x"}"#.utf8)) else { Issue.record("odd"); return }
        #expect(odd.mesh == nil)
    }

    @Test func eventsAreStampedWithTheirGroup() throws {
        let json = #"{"type":"sessions","machine_id":"mac","sessions":[{"session_id":"s1"}]}"#
        let ev = try #require(ServerEvent.decode(Data(json.utf8)))
        guard case .sessions(_, let list) = ev.stamped("g1") else { Issue.record("sessions"); return }
        #expect(list.first?.key == SessionKey(group: "g1", machineID: "mac", sessionID: "s1"))
        guard case .sessions(_, let plain) = ev.stamped("") else { Issue.record("plain"); return }
        #expect(plain.first?.group == "")
        let items = try #require(ServerEvent.decode(Data(#"{"type":"delta","machine_id":"mac","session_id":"s1","text":"x"}"#.utf8)))
        guard case .delta(let k, _) = items.stamped("g1") else { Issue.record("delta"); return }
        #expect(k.group == "g1")
    }

    // MARK: Live Activity

    @Test func fleetsMergeAndAnotherGroupsRowsSayTheirGroup() {
        let a = FleetState(phase: .working, working: 2, items: [.init(id: "mac/s1", title: "A", kind: .working)], workingSince: 100)
        let b = FleetState(phase: .needsYou, needsYou: 1, unread: 1,
                           items: [.init(id: "mac/s9", title: "B", kind: .permission, interaction: "ix1"), .init(id: "mac/s8", title: "C", kind: .unread)],
                           workingSince: 50)
        let m = FleetMerge.merge([("", a), ("g1", b)], base: a)
        #expect(m.phase == .needsYou && m.needsYou == 1 && m.working == 2 && m.unread == 1 && m.workingSince == 50)
        #expect(m.items.map(\.id) == ["g1|mac/s9", "mac/s1", "g1|mac/s8"]) // requests first
        #expect(m.items.first?.interaction == "g1|ix1")
        #expect(FleetMerge.split("g1|ix1") == ("g1", "ix1"))
        #expect(FleetMerge.split("ix1") == (nil, "ix1"))
        // The row's deep link names the group too ("g1|mac" / "s9"), read back as the key.
        let key = m.items.first?.key
        #expect(key.flatMap { SessionKey(path: $0.machine + "/" + $0.session) } == SessionKey(group: "g1", machineID: "mac", sessionID: "s9"))
    }

    // MARK: Connection

    @MainActor @Test func severalGroupsConnectOnlyWhileNoneIsUp() {
        let p = ConnectionStatus.phase(network:links:catchingUp:)
        #expect(p(true, [(.connected, false), (.failed("x"), false)], false) == .online) // one group down: the rest is live
        #expect(p(true, [(.connecting, false), (.failed("x"), false)], false) == .connecting)
        #expect(p(true, [(.connected, true), (.failed("x"), false)], false) == .connecting) // the only one up is stalled
        #expect(p(false, [(.connected, false), (.connected, false)], false) == .waitingForNetwork)
        #expect(p(true, [(.connected, false), (.idle, false)], true) == .updating) // an idle one is not counted
        // One group: exactly the one-link rule.
        #expect(p(true, [(.connected, true)], false) == .connecting)
        #expect(p(true, [], false) == .online)
    }

    // MARK: Push keys

    @Test func eachGroupsKeyOpensItsOwnPushesAndSaysWhose() throws {
        let home = P256.KeyAgreement.PrivateKey(), work = P256.KeyAgreement.PrivateKey()
        let payload: [String: Any] = ["aps": ["alert": ["title": "需要你授权"]], "machine_id": "mac", "session_id": "s1",
                                      "iat": Date.now.timeIntervalSince1970]
        let sealed = try Self.seal(payload, to: work.publicKey)
        let content = UNMutableNotificationContent()
        content.body = "有新消息"
        content.userInfo = ["e": sealed]
        let (out, outcome) = PushCrypto.service(content, keys: { [("", home), ("g1", work)] })
        #expect(outcome == .opened && out.title == "需要你授权")
        #expect(out.userInfo[PushCrypto.groupKey] as? String == "g1")
        // The authenticated default key overrides any untrusted outer group, including a non-default one.
        let mine = try Self.seal(payload, to: home.publicKey)
        content.userInfo = ["e": mine, PushCrypto.groupKey: "untrusted"]
        let (plain, _) = PushCrypto.service(content, keys: { [("", home), ("g1", work)] })
        #expect(plain.userInfo[PushCrypto.groupKey] as? String == "")
        #expect(plain.userInfo[LegacyNames.pushGroupKey] as? String == "")
        #expect(PushCrypto.opened(["e": sealed], keys: [("", home), ("g1", work)])?.group == "g1")
        #expect(PushCrypto.account(group: "") == "push-key" && PushCrypto.account(group: "g1") == "push-key.g1")
    }

    /// What the hub does (pushcrypto): HPKE to the phone's key, the encapsulated key first.
    static func seal(_ payload: [String: Any], to key: P256.KeyAgreement.PublicKey) throws -> String {
        var sender = try HPKE.Sender(recipientKey: key, ciphersuite: PushCrypto.suite, info: PushCrypto.info)
        let body = try sender.seal(JSONSerialization.data(withJSONObject: payload))
        return (sender.encapsulatedKey + body).base64EncodedString()
    }
}

private final class Counter: @unchecked Sendable {
    private let lock = NSLock()
    private var n = 0
    var count: Int { lock.withLock { n } }
    func bump() { lock.withLock { n += 1 } }
}

/// The pairing must not get lost (docs/protocol/multi-hub.md「Storage」): a keychain that cannot be read now is unknown, not empty,
/// and nothing is written over it; the old single pairing goes only once the registry is written and reads back.
struct HubStoreTests {
    private static func defaults() -> UserDefaults {
        let name = "HubStoreTests." + UUID().uuidString
        let d = UserDefaults(suiteName: name)!
        d.removePersistentDomain(forName: name)
        return d
    }

    private static let legacy = ServerConfig(url: URL(string: "http://hub.example.com:18660")!, token: "t")
    private static let watch = ServerConfig(url: URL(string: "http://hub.example.com:18660")!, token: "w")

    private static func withLegacy(_ kc: FakeKeychain, _ d: UserDefaults) throws {
        kc.items[Keychain.legacyServerAccount] = try JSONEncoder().encode(legacy)
        kc.items[Keychain.legacyWatchAccount] = try JSONEncoder().encode(watch)
        d.set("dev_old", forKey: HubStore.legacyDeviceIDKey)
    }

    @Test func theOldPairingMovesIntoTheDefaultGroup() throws {
        let kc = FakeKeychain(), d = Self.defaults()
        try Self.withLegacy(kc, d)
        guard case .registry(let r) = HubStore.read(kc.access, defaults: d) else { Issue.record("not read"); return }
        #expect(r.hubs.count == 1 && r.hubs[0].group == "" && r.hubs[0].config == Self.legacy)
        #expect(r.hubs[0].deviceID == "dev_old" && r.hubs[0].watch == Self.watch)
        #expect(kc.items["hubs"] != nil)
        #expect(kc.items[Keychain.legacyServerAccount] == nil && kc.items[Keychain.legacyWatchAccount] == nil)
        #expect(d.string(forKey: HubStore.legacyDeviceIDKey) == nil)
        // Read again: the same registry, from its own item.
        #expect(HubStore.read(kc.access, defaults: d) == .registry(r))
    }

    @Test func aMigrationThatDidNotStickKeepsTheOldItems() throws {
        let kc = FakeKeychain(), d = Self.defaults()
        try Self.withLegacy(kc, d)
        kc.writesFail = true
        guard case .registry(let r) = HubStore.read(kc.access, defaults: d) else { Issue.record("not read"); return }
        #expect(r.hubs.first?.config == Self.legacy) // this launch goes on from memory
        #expect(kc.items["hubs"] == nil)
        #expect(kc.items[Keychain.legacyServerAccount] != nil && kc.items[Keychain.legacyWatchAccount] != nil)
        #expect(d.string(forKey: HubStore.legacyDeviceIDKey) == "dev_old")
        // A write that says it worked but does not read back the same: still kept.
        kc.writesFail = false
        kc.writesGarble = true
        _ = HubStore.read(kc.access, defaults: d)
        #expect(kc.items[Keychain.legacyServerAccount] != nil && d.string(forKey: HubStore.legacyDeviceIDKey) == "dev_old")
        // The next launch, with a keychain that takes it: moved and dropped.
        kc.writesGarble = false
        kc.items["hubs"] = nil
        guard case .registry(let again) = HubStore.read(kc.access, defaults: d) else { Issue.record("not read"); return }
        #expect(again.hubs.first?.config == Self.legacy && kc.items[Keychain.legacyServerAccount] == nil)
    }

    @Test func aReadThatFailsIsUnknownAndTouchesNothing() throws {
        let kc = FakeKeychain(), d = Self.defaults()
        let saved = HubRegistry(hubs: [PairedHub(config: Self.legacy, addedAt: .distantPast)])
        kc.items["hubs"] = try JSONEncoder().encode(saved)
        kc.readsFail = ["hubs"]
        #expect(HubStore.read(kc.access, defaults: d) == .unreadable)
        #expect(HubStore.load(kc.access).hubs.isEmpty) // read-only callers see nothing paired
        // What the app does with an unknown registry (`AppModel.saveRegistry`): no write, and no delete for an empty one.
        #expect(!HubStore.save(HubRegistry(), known: false, kc.access, defaults: d))
        #expect(!HubStore.save(saved, known: false, kc.access, defaults: d))
        #expect(kc.writes == 0 && kc.deletes.isEmpty)
        #expect(kc.items["hubs"] != nil)
        // Readable again: it is all there.
        kc.readsFail = []
        #expect(HubStore.read(kc.access, defaults: d) == .registry(saved))
    }

    @Test func anOldPairingThatCannotBeReadIsNotMigratedOrDropped() throws {
        let kc = FakeKeychain(), d = Self.defaults()
        try Self.withLegacy(kc, d)
        kc.readsFail = [Keychain.legacyServerAccount]
        #expect(HubStore.read(kc.access, defaults: d) == .unreadable)
        kc.readsFail = [Keychain.legacyWatchAccount] // the watch's credential would be lost: not now either
        #expect(HubStore.read(kc.access, defaults: d) == .unreadable)
        #expect(kc.writes == 0 && kc.deletes.isEmpty && d.string(forKey: HubStore.legacyDeviceIDKey) == "dev_old")
    }

    @Test func aRegistryThisBuildCannotDecodeIsKept() {
        let kc = FakeKeychain(), d = Self.defaults()
        kc.items["hubs"] = Data("{\"hubs\": 3}".utf8)
        #expect(HubStore.read(kc.access, defaults: d) == .unreadable)
        #expect(kc.writes == 0 && kc.deletes.isEmpty)
    }

    @Test func nothingPairedIsEmptyAndUnpairingDropsTheOldItemsToo() throws {
        let kc = FakeKeychain(), d = Self.defaults()
        #expect(HubStore.read(kc.access, defaults: d) == .registry(HubRegistry()))
        try Self.withLegacy(kc, d)
        kc.items["hubs"] = try JSONEncoder().encode(HubRegistry(hubs: [PairedHub(config: Self.legacy, addedAt: .distantPast)]))
        #expect(HubStore.save(HubRegistry(), known: true, kc.access, defaults: d))
        #expect(kc.items.isEmpty) // registry and the old pairing: it would come back as a migration otherwise
        #expect(HubStore.read(kc.access, defaults: d) == .registry(HubRegistry()))
    }
}

/// An in-memory keychain whose reads can fail and whose writes can not stick.
private final class FakeKeychain: @unchecked Sendable {
    private let lock = NSLock()
    private var _items: [String: Data] = [:]
    var items: [String: Data] {
        get { lock.withLock { _items } }
        set { lock.withLock { _items = newValue } }
    }
    var readsFail = Set<String>()
    var writesFail = false
    /// Writes report success but keep other bytes.
    var writesGarble = false
    private(set) var writes = 0
    private(set) var deletes: [String] = []

    var access: KeychainAccess {
        KeychainAccess(
            read: { [self] account in
                lock.withLock {
                    if readsFail.contains(account) { return .failed(errSecInteractionNotAllowed) }
                    return _items[account].map { .found($0) } ?? .missing
                }
            },
            write: { [self] data, account in
                lock.withLock {
                    writes += 1
                    if writesFail { return false }
                    _items[account] = writesGarble ? Data("x".utf8) : data
                    return true
                }
            },
            delete: { [self] account in
                lock.withLock {
                    deletes.append(account)
                    _items[account] = nil
                }
            })
    }
}

/// Direct and relayed multi-address pairing (#19592, #24110), identity verification, and cold-start routing.
struct PairingViaTests {
    private static func ip(_ parts: Int...) -> String { parts.map(String.init).joined(separator: ".") }

    private static func q(_ raw: String) -> String {
        raw.addingPercentEncoding(withAllowedCharacters: .alphanumerics)!
    }

    private static func makePairLink(url: String, token: String = "jp_pair", hub: String? = nil,
                                     alt: [String] = [], via: [String] = [], fingerprint: String? = nil, tlsPort: Int? = nil) -> String {
        var parts = ["url=" + q(url), "token=" + q(token)]
        if let hub { parts.append("hub=" + q(hub)) }
        for a in alt { parts.append("alt=" + q(a)) }
        for v in via { parts.append("via=" + q(v)) }
        if let fingerprint { parts.append("fp=" + q(fingerprint)) }
        if let tlsPort { parts.append("tls=\(tlsPort)") }
        return "persona://pair?" + parts.joined(separator: "&")
    }

    @MainActor private func freshModel() throws -> (AppModel, [HubRegistryBox]) {
        let box = HubRegistryBox()
        let model = AppModel(
            stateFolder: FileManager.default.temporaryDirectory.appending(path: "pair-via-" + UUID().uuidString),
            readHubRegistry: { .registry(HubRegistry()) }
        )
        model.linkHooksForTests = (transport: try #require(FakeHub().client.transport), socket: { SyncSocket() })
        model.saveRegistryForTests = { box.saved.append($0) }
        return (model, [box])
    }

    @Test func pairingLinkParsesViaAltLimitsAndSchemePolicy() throws {
        let lanHTTP = "http://\(Self.ip(192, 168, 1, 25)):18660"
        let manyVia = (1...12).map { "https://m\($0).example.com" }
        let raw = Self.makePairLink(
            url: "https://center.example.com",
            token: "jp_tok",
            hub: "hub-center",
            alt: ["https://center.example.com/", "https://center-alt.example.com:443", lanHTTP],
            via: [
                "https://center.example.com",       // duplicates primary url
                "https://center-alt.example.com",   // duplicates alt
                "http://member.example.com",        // plain http non-loopback: rejected
                lanHTTP,                            // plain http private LAN: rejected
                "https://user:pass@m0.example.com", // userinfo: rejected
                "https://m0.example.com?x=1",       // query: rejected
                "https://m0.example.com#frag",      // fragment: rejected
                "ftp://m0.example.com",             // wrong scheme: rejected
                "https://localhost:18763",          // loopback HTTPS: rejected
                "http://127.0.0.1:18762",           // loopback http: DEBUG only
                "http://localhost:18763",           // loopback http: DEBUG only
                "http://[::1]:18764"                // loopback http: DEBUG only
            ] + manyVia + ["https://M1.EXAMPLE.COM:443/"] // duplicate of m1
        )

        // Release policy: `via` accepts ONLY https (loopback http rejected), capped at 8.
        let release = try #require(PairingLink(link: raw, allowDebugLoopbackHTTP: false))
        #expect(release.hubID == "hub-center")
        #expect(release.usesViaPairing)
        #expect(release.alt.map(\.absoluteString) == ["https://center-alt.example.com:443", lanHTTP])
        #expect(release.via.count == PairingLink.maxViaCandidates)
        #expect(release.via.map(\.absoluteString) == (1...8).map { "https://m\($0).example.com" })

        // DEBUG policy: loopback http is allowed in `via`, non-loopback http still rejected, still capped at 8.
        let debug = try #require(PairingLink(link: raw, allowDebugLoopbackHTTP: true))
        #expect(debug.via.count == PairingLink.maxViaCandidates)
        #expect(debug.via.prefix(3).map(\.absoluteString) == ["http://127.0.0.1:18762", "http://localhost:18763", "http://[::1]:18764"])
        #expect(debug.via.dropFirst(3).map(\.absoluteString) == (1...5).map { "https://m\($0).example.com" })

        // Candidates rank center (url, alt) ahead of via members, all expecting hub_id or center.hub_id.
        let candidates = release.pairingCandidates()
        #expect(candidates.first?.center == true && candidates.first?.address == 0)
        #expect(candidates[1].center == true && candidates[1].address == 1)
        #expect(candidates[3].center == false && candidates[3].address == 0)
        #expect(candidates.allSatisfy { $0.hubID == "hub-center" && $0.allowCenter })

        // Legacy links: missing `via` or missing `hub` never enter `via` pairing.
        let noVia = try #require(PairingLink(link: Self.makePairLink(url: "https://center.example.com", hub: "hub-center", alt: ["https://alt.example.com"])))
        #expect(!noVia.usesViaPairing)
        let noHub = try #require(PairingLink(link: Self.makePairLink(url: "https://center.example.com", via: ["https://m1.example.com"])))
        #expect(!noHub.usesViaPairing)
        let loopbackOnlyInRelease = try #require(PairingLink(
            link: Self.makePairLink(url: "http://127.0.0.1:18761", hub: "hub-center", via: ["http://127.0.0.1:18762"]),
            allowDebugLoopbackHTTP: false
        ))
        #expect(loopbackOnlyInRelease.via.isEmpty && !loopbackOnlyInRelease.usesViaPairing)
    }

    @Test func alternateAddressesAcceptOnlySafeSchemesAndScopes() throws {
        let ipv4 = "http://\(Self.ip(192, 168, 1, 25)):18660"
        let lan = ["http://test-hub.local:18660", ipv4]
        let loopback = ["http://127.0.0.1:1", "http://[::1]:2", "http://localhost:3"]
        let loopbackHTTPS = ["https://127.0.0.1:1", "https://[::1]:2", "https://localhost.:3"]
        let rejected = [
            "http://public.example.com", "http://\(Self.ip(8, 8, 8, 8))",
            "http://\(Self.ip(169, 254, 1, 2))", "https://[fe80::1]",
            "ftp://test-hub.local", "https://example.com/" + String(repeating: "a", count: 2048)
        ]
        let https = ["https://backup.example.com"] + (0..<9).map { "https://backup\($0).example.com" }
        let raw = Self.makePairLink(url: "https://hub.example.com",
                                    alt: rejected + loopbackHTTPS + loopback + ["HTTP://TEST-HUB.local:18660/"] + lan + https)
        let release = try #require(PairingLink(link: raw, allowDebugLoopbackHTTP: false))
        #expect(release.alt.map(\.absoluteString) == Array((lan + https).prefix(PairingLink.maxAltCandidates)))
        let debug = try #require(PairingLink(link: raw, allowDebugLoopbackHTTP: true))
        #expect(debug.alt.map(\.absoluteString) == Array((loopback + lan + https).prefix(PairingLink.maxAltCandidates)))
        for address in rejected {
            #expect(HubAddressInput(address, existing: []) != .ready(URL(string: address)!))
        }
        for address in lan {
            #expect(HubAddressInput(address, existing: []) == .ready(URL(string: address)!))
        }
    }

    @Test func tlsFingerprintHashesTheEncodedSubjectPublicKeyInfo() throws {
        // A public P-256 test certificate and its SPKI SHA-256 as computed by OpenSSL.
        let encodedCertificate = """
            MIIBYTCCAQigAwIBAgIUC/aBWVgWZ9MU2OT8KSNw9t02ckwwCgYIKoZIzj0EAwIw
            FzEVMBMGA1UEAwwMdGVzdC5pbnZhbGlkMB4XDTI2MTIwNjA4MTg1M1oXDTI2MTIw
            NzA4MTg1M1owFzEVMBMGA1UEAwwMdGVzdC5pbnZhbGlkMFkwEwYHKoZIzj0CAQYI
            KoZIzj0DAQcDQgAE2VO7OhQ9hnfgpQBu4HKkcxTlTD1Ye8WnXprnXrK/CNAZ+A59
            /X0sAZtt74KNcZB8q6fZ7C4f5jdF7X3V8/Uz8KMyMDAwHQYDVR0OBBYEFAO8I72j
            kmpQ9P9JZHKgaORZZ6glMA8GA1UdEwEB/wQFMAMBAf8wCgYIKoZIzj0EAwIDRwAw
            RAIgJCB+yPcAwYV5qnBIHcSjfIT8DAfYo7Gl5bdRcBZHXNICIAwf6QXf1bSAkY95
            LBCk10ui3mguDuNjpU6rcfyrUftk
            """
        let certificate = try #require(Data(base64Encoded: encodedCertificate.filter { !$0.isWhitespace }))
        let expected = try #require(Data(base64Encoded: "/ystjiGWse8zjc691pex+e0TozxxIahFxpkaKmJgBYg="))
        #expect(HubTLSPin.fingerprint(of: certificate) == expected)
        #expect(HubTLSPin.fingerprint(of: Data(certificate.prefix(192))) == nil)
    }

    @Test func pairCodeDecodesOptionalViaArray() throws {
        let withVia = #"{"token":"jp_1","expires_at":"2026-12-01T00:00:00Z","pair_url":"persona://pair?url=https%3A%2F%2Fc.example.com&token=jp_1","via":["https://m1.example.com","https://m2.example.com"]}"#
        let decodedWith = try JSON.decoder.decode(APIClient.PairCode.self, from: Data(withVia.utf8))
        #expect(decodedWith.via == ["https://m1.example.com", "https://m2.example.com"])

        let withoutVia = #"{"token":"jp_2","expires_at":"2026-12-01T00:00:00Z","pair_url":"persona://pair?url=https%3A%2F%2Fc.example.com&token=jp_2"}"#
        let decodedWithout = try JSON.decoder.decode(APIClient.PairCode.self, from: Data(withoutVia.utf8))
        #expect(decodedWithout.via == nil)

        let memberHealth = #"{"hub_id":"hub-member","hub_name":"成员","center":{"hub_id":"hub-center"}}"#
        let identity = try JSON.decoder.decode(APIClient.Identity.self, from: Data(memberHealth.utf8))
        #expect(identity.hubID == "hub-member" && identity.center?.hubID == "hub-center")
    }

    @Test func healthOutcomeAcceptsMatchingHubOrCenterAndRejectsMismatch() {
        let centerJSON = Data(#"{"ok":true,"hub_id":"hub-center","hub_name":"中心"}"#.utf8)
        let memberJSON = Data(#"{"ok":true,"hub_id":"hub-member","hub_name":"成员","center":{"hub_id":"hub-center"}}"#.utf8)
        let otherMemberJSON = Data(#"{"ok":true,"hub_id":"hub-member","center":{"hub_id":"hub-other"}}"#.utf8)
        let otherStandaloneJSON = Data(#"{"ok":true,"hub_id":"hub-other"}"#.utf8)
        let bareJSON = Data(#"{"ok":true}"#.utf8)
        let sickJSON = Data(#"{"ok":false,"hub_id":"hub-center"}"#.utf8)

        let direct = HubRoute.healthOutcome(status: 200, data: centerJSON, expectedHubID: "hub-center", allowCenter: true)
        #expect(direct.outcome == .answers && direct.identity?.hubID == "hub-center" && direct.identity?.centerHubID == nil)

        let viaMember = HubRoute.healthOutcome(status: 200, data: memberJSON, expectedHubID: "hub-center", allowCenter: true)
        #expect(viaMember.outcome == .answers && viaMember.identity?.hubID == "hub-member" && viaMember.identity?.centerHubID == "hub-center")

        // Client-added address probes keep allowCenter == false: a member hub is not accepted there.
        let addedAddrRejectsMember = HubRoute.healthOutcome(status: 200, data: memberJSON, expectedHubID: "hub-center", allowCenter: false)
        #expect(addedAddrRejectsMember.outcome == .notYourHub)

        // Neither hub_id nor center.hub_id matches -> .notYourHub.
        #expect(HubRoute.healthOutcome(status: 200, data: otherMemberJSON, expectedHubID: "hub-center", allowCenter: true).outcome == .notYourHub)
        #expect(HubRoute.healthOutcome(status: 200, data: otherStandaloneJSON, expectedHubID: "hub-center", allowCenter: true).outcome == .notYourHub)
        // Missing both ids, ok:false, or non-200 -> .unreachable.
        #expect(HubRoute.healthOutcome(status: 200, data: bareJSON, expectedHubID: "hub-center", allowCenter: true).outcome == .unreachable)
        #expect(HubRoute.healthOutcome(status: 200, data: sickJSON, expectedHubID: "hub-center", allowCenter: true).outcome == .unreachable)
        #expect(HubRoute.healthOutcome(status: 503, data: centerJSON, expectedHubID: "hub-center", allowCenter: true).outcome == .unreachable)
    }

    @MainActor @Test func pairThroughMemberOnlyExchangesTokenVerifiesHelloAndPersistsColdStartRoute() async throws {
        let (model, boxes) = try freshModel()
        let savedBox = boxes[0]
        let centerURL = "https://center.example.com"
        let memberURL = "https://member.example.com"
        let lanURL = "https://test-hub.local:18662"
        let fingerprint = String(repeating: "A", count: 43)
        let pin = try #require(HubTLSPin(fingerprint))
        let link = try #require(PairingLink(link: Self.makePairLink(url: centerURL, token: "jp_center_once", hub: "hub-center",
                                                                 alt: [lanURL], via: [memberURL], fingerprint: fingerprint, tlsPort: 18662)))

        let centerHub = FakeHub(url: centerURL)
        let memberHub = FakeHub(url: memberURL)
        memberHub.on("POST", "/api/v1/auth/tokens", json: #"{"id":"dev_c1","token":"jd_center_1","role":"full","name":"Phone"}"#)
        memberHub.on("GET", "/api/v1/machines", json: #"{"machines":[{"id":"mac","name":"中心 MacBook","kind":"ssh","online":true}]}"#)

        let tokenURLs = StringLog()
        let helloTokens = StringLog()
        model.pairingInspectForTests = { candidate in
            if candidate.url.absoluteString == memberURL {
                return (.answers, .init(hubID: "hub-member", hubName: "成员", centerHubID: "hub-center"))
            }
            return (.unreachable, nil)
        }
        model.pairingClientForTests = { config in
            #expect(config.spkiPin == nil) // A relay uses its own certificate.
            tokenURLs.add("\(config.url.absoluteString)|\(config.token)")
            var c = config.url.absoluteString == memberURL ? memberHub.client : centerHub.client
            c.config = config
            return c
        }
        model.pairingHelloForTests = { config in
            helloTokens.add("\(config.url.absoluteString)|\(config.token)")
            return HubHello(
                hubID: "hub-center",
                hubName: "中心",
                mesh: [
                    MeshHub(hubID: "hub-center", name: "中心", online: true, isSelf: true, endpoints: [centerURL], center: true),
                    MeshHub(hubID: "hub-member", name: "成员", online: true, isSelf: false, endpoints: [memberURL], center: false)
                ]
            )
        }

        try await model.pair(link)

        // Token exchange and machines went ONLY to the member, never to the unreachable center.
        #expect(centerHub.requests.isEmpty)
        #expect(memberHub.sent("POST", "/api/v1/auth/tokens").count == 1)
        #expect(memberHub.sent("GET", "/api/v1/machines").count == 1)
        #expect(tokenURLs.items == ["\(memberURL)|jp_center_once", "\(memberURL)|jd_center_1"])
        #expect(helloTokens.items == ["\(memberURL)|jd_center_1"])

        // Saved pairing holds the center's URL + center-issued credential + member in mesh.
        #expect(savedBox.saved.count == 1)
        let paired = try #require(model.registry.hubs.first)
        #expect(paired.config.url.absoluteString == centerURL)
        #expect(paired.config.token == "jd_center_1")
        #expect(paired.deviceID == "dev_c1")
        #expect(paired.hubID == "hub-center")
        #expect(paired.hubName == "中心")
        #expect(paired.config.spkiPin == nil) // The public reverse proxy uses system trust.
        #expect(paired.addresses == [HubAddress(url: URL(string: lanURL)!, spkiPin: pin)])
        #expect(model.machines.map(\.name) == ["中心 MacBook"])

        // Cold-start round-trip through HubStore keeps member candidate; routing prefers center, falls back to member,
        // and recovers to center when center answers again.
        let kc = FakeKeychain()
        #expect(HubStore.save(model.registry, known: true, kc.access))
        guard case .registry(let reloaded) = HubStore.read(kc.access) else { Issue.record("cold-start read failed"); return }
        let candidates = HubRoute.candidates(reloaded, group: "")
        #expect(candidates.map(\.url.absoluteString) == [centerURL, lanURL, memberURL])
        #expect(candidates.map(\.center) == [true, true, false])
        #expect(candidates.map(\.config.spkiPin) == [nil, pin, nil])
        #expect(candidates.allSatisfy { $0.config.token == "jd_center_1" })
        let whileCenterDown = await HubRoute.pick(candidates) { $0.url.absoluteString == memberURL }
        #expect(whileCenterDown?.url.absoluteString == memberURL)
        let afterCenterRecovers = await HubRoute.pick(candidates) { c in
            if c.url.absoluteString == centerURL { try? await Task.sleep(for: .milliseconds(50)) }
            return true
        }
        #expect(afterCenterRecovers?.url.absoluteString == centerURL)
    }

    @Test func meshWithMemberFallbackPreservesMemberWhenHelloMeshOmitsIt() throws {
        let centerURL = "https://center.example.com"
        let memberURL = URL(string: "https://member-proxy.example.com")!
        // Even if hello.mesh is nil or lacks the via URL, meshWithMember records center + winning member URL.
        let built = HubRoute.meshWithMember(nil, centerID: "hub-center", centerName: "中心",
                                            memberID: "hub-member", memberName: "成员", memberURL: memberURL)
        let paired = PairedHub(config: ServerConfig(url: URL(string: centerURL)!, token: "jd_1"),
                               hubID: "hub-center", hubName: "中心", mesh: built)
        let candidates = HubRoute.candidates(HubRegistry(hubs: [paired]), group: "")
        #expect(candidates.map(\.url.absoluteString) == [centerURL, memberURL.absoluteString])
        #expect(candidates.map(\.center) == [true, false])
    }

    @MainActor @Test func pairViaPrefersCenterWhenBothCenterAndMemberAnswer() async throws {
        let (model, _) = try freshModel()
        let centerURL = "https://center.example.com"
        let memberURL = "https://member.example.com"
        let link = try #require(PairingLink(link: Self.makePairLink(url: centerURL, token: "jp_both", hub: "hub-center", via: [memberURL])))

        let centerHub = FakeHub(url: centerURL)
        let memberHub = FakeHub(url: memberURL)
        centerHub.on("POST", "/api/v1/auth/tokens", json: #"{"id":"dev_direct","token":"jd_direct","role":"full","name":"Phone"}"#)
        centerHub.on("GET", "/api/v1/machines", json: #"{"machines":[]}"#)

        model.pairingInspectForTests = { candidate in
            if candidate.url.absoluteString == centerURL {
                try? await Task.sleep(for: .milliseconds(50))
                return (.answers, .init(hubID: "hub-center", hubName: "中心", centerHubID: nil))
            }
            return (.answers, .init(hubID: "hub-member", hubName: "成员", centerHubID: "hub-center"))
        }
        model.pairingClientForTests = { config in
            var c = config.url.absoluteString == centerURL ? centerHub.client : memberHub.client
            c.config = config
            return c
        }
        model.pairingHelloForTests = { _ in HubHello(hubID: "hub-center", hubName: "中心") }

        try await model.pair(link)

        #expect(centerHub.sent("POST", "/api/v1/auth/tokens").count == 1)
        #expect(memberHub.requests.isEmpty)
        #expect(model.registry.hubs.first?.config.url.absoluteString == centerURL)
        #expect(model.registry.hubs.first?.config.token == "jd_direct")
    }

    @MainActor @Test func pairViaRejectsWrongHealthIdentityWithoutSendingTokenOrSaving() async throws {
        let (model, boxes) = try freshModel()
        let savedBox = boxes[0]
        let centerURL = "https://center.example.com"
        let memberURL = "https://stranger.example.com"
        let link = try #require(PairingLink(link: Self.makePairLink(url: centerURL, token: "jp_secret", hub: "hub-center", via: [memberURL])))

        let clientCalls = Counter()
        let helloCalls = Counter()
        model.pairingInspectForTests = { candidate in
            if candidate.url.absoluteString == memberURL {
                // Neither hub_id nor center.hub_id matches "hub-center".
                return HubRoute.healthOutcome(
                    status: 200,
                    data: Data(#"{"ok":true,"hub_id":"hub-stranger","center":{"hub_id":"hub-other"}}"#.utf8),
                    expectedHubID: candidate.hubID,
                    allowCenter: candidate.allowCenter
                )
            }
            return (.unreachable, nil)
        }
        model.pairingClientForTests = { config in
            clientCalls.bump()
            return APIClient(config: config)
        }
        model.pairingHelloForTests = { _ in
            helloCalls.bump()
            return HubHello(hubID: "hub-center")
        }

        await #expect(throws: PairProbeError(outcome: .notYourHub)) {
            try await model.pair(link)
        }
        #expect(clientCalls.count == 0)
        #expect(helloCalls.count == 0)
        #expect(savedBox.saved.isEmpty)
        #expect(model.registry.hubs.isEmpty)
    }

    @MainActor @Test(arguments: ["hub-impostor", nil] as [String?])
    func pairViaRejectsMismatchedHelloHubIDWithoutSaving(helloHubID: String?) async throws {
        let (model, boxes) = try freshModel()
        let savedBox = boxes[0]
        let centerURL = "https://center.example.com"
        let memberURL = "https://member.example.com"
        let link = try #require(PairingLink(link: Self.makePairLink(url: centerURL, token: "jp_hello_check", hub: "hub-center", via: [memberURL])))

        let memberHub = FakeHub(url: memberURL)
        memberHub.on("POST", "/api/v1/auth/tokens", json: #"{"id":"dev_bad","token":"jd_bad","role":"full","name":"Phone"}"#)
        memberHub.on("GET", "/api/v1/machines", json: #"{"machines":[]}"#)

        model.pairingInspectForTests = { candidate in
            candidate.url.absoluteString == memberURL
                ? (.answers, .init(hubID: "hub-member", hubName: "成员", centerHubID: "hub-center"))
                : (.unreachable, nil)
        }
        model.pairingClientForTests = { config in
            var c = memberHub.client
            c.config = config
            return c
        }
        model.pairingHelloForTests = { _ in HubHello(hubID: helloHubID, hubName: "Impostor") }

        await #expect(throws: PairProbeError(outcome: .notYourHub)) {
            try await model.pair(link)
        }
        #expect(memberHub.sent("GET", "/api/v1/machines").isEmpty)
        #expect(savedBox.saved.isEmpty)
        #expect(model.registry.hubs.isEmpty)
        #expect(model.tradedTokens.isEmpty)
    }

    @MainActor @Test func pairViaDuplicateScanKeepsExistingDeviceToken() async throws {
        let (model, _) = try freshModel()
        let centerURL = "https://center.example.com"
        let memberURL = "https://member.example.com"
        var existing = PairedHub(config: ServerConfig(url: URL(string: centerURL)!, token: "jd_existing"),
                                 hubID: "hub-center", hubName: "中心", deviceID: "dev_existing")
        existing.tradedPairing = DeviceCredentialTrade.fingerprint("jp_dup")
        model.registry = HubRegistry(hubs: [existing])

        let link = try #require(PairingLink(link: Self.makePairLink(url: centerURL, token: "jp_dup", hub: "hub-center", via: [memberURL])))
        let memberHub = FakeHub(url: memberURL)
        memberHub.on("GET", "/api/v1/machines", json: #"{"machines":[]}"#)
        model.pairingInspectForTests = { candidate in
            candidate.url.absoluteString == memberURL
                ? (.answers, .init(hubID: "hub-member", hubName: "成员", centerHubID: "hub-center"))
                : (.unreachable, nil)
        }
        model.pairingClientForTests = { config in
            var c = memberHub.client
            c.config = config
            return c
        }
        model.pairingHelloForTests = { _ in HubHello(hubID: "hub-center", hubName: "中心") }

        try await model.pair(link)
        #expect(memberHub.sent("POST", "/api/v1/auth/tokens").isEmpty)
        #expect(model.registry.hubs.count == 1)
        #expect(model.registry.hubs[0].config.token == "jd_existing")
        #expect(model.registry.hubs[0].deviceID == "dev_existing")
    }

    @MainActor @Test(arguments: [true, false], [true, false])
    func alternatePairingPersistsEveryDirectRoute(primaryAnswers: Bool, includesHubID: Bool) async throws {
        let (model, boxes) = try freshModel()
        let primary = "https://hub.example.com"
        let lan = "http://test-hub.local:18660"
        let backup = "https://backup.example.com"
        let winner = primaryAnswers ? primary : lan
        let link = try #require(PairingLink(link: Self.makePairLink(
            url: primary, hub: includesHubID ? "hub-target" : nil, alt: [lan, "HTTPS://BACKUP.example.com/", backup]
        )))
        #expect(!link.usesViaPairing)

        let destination = FakeHub(url: winner)
        destination.on("POST", "/api/v1/auth/tokens", json: #"{"id":"dev_alt","token":"jd_alt","role":"full"}"#)
        destination.on("GET", "/api/v1/machines", json: #"{"machines":[]}"#)
        let probed = StringLog()
        model.pairingInspectForTests = { candidate in
            let address = candidate.url.absoluteString
            probed.add(address)
            #expect(candidate.hubID == (includesHubID ? "hub-target" : nil))
            #expect(!candidate.allowCenter)
            if address == primary && !primaryAnswers { return (.unreachable, nil) }
            guard address == primary || address == lan else { return (.unreachable, nil) }
            return HubRoute.healthOutcome(status: 200, data: Data(#"{"ok":true,"hub_id":"hub-target"}"#.utf8),
                                          expectedHubID: candidate.hubID, allowCenter: candidate.allowCenter)
        }
        model.pairingClientForTests = { config in
            #expect(config.url.absoluteString == winner)
            var client = destination.client
            client.config = config
            return client
        }
        model.pairingHelloForTests = { config in
            #expect(config.url.absoluteString == winner && config.token == "jd_alt")
            return HubHello(hubID: "hub-target")
        }
        model.routeCheckForTests = { $0.url.absoluteString == winner ? .answers : .unreachable }

        try await model.pair(link)
        let requests = probed.items
        #expect(requests.first == primary)
        #expect(requests.contains(winner))
        #expect(Set(requests).count == requests.count)
        #expect(destination.sent("POST", "/api/v1/auth/tokens").count == 1)
        let savedRegistry = try #require(boxes[0].saved.last)
        let paired = try #require(savedRegistry.hubs.first)
        #expect(paired.hubID == "hub-target" && paired.config.url.absoluteString == winner)
        #expect(paired.addresses?.map(\.url.absoluteString) == [primaryAnswers ? lan : primary, backup])

        let restored = try JSONDecoder().decode(HubRegistry.self, from: JSONEncoder().encode(savedRegistry))
        let routes = HubRoute.candidates(restored, group: paired.group)
        #expect(routes.map(\.url.absoluteString) == [winner, primaryAnswers ? lan : primary, backup])
        #expect(routes.allSatisfy { $0.config.token == "jd_alt" })
        #expect(model.link(paired.group)?.live.route != nil)
        let fallback = await HubRoute.answering(routes) { $0.url.absoluteString == (primaryAnswers ? lan : primary) }
        #expect(fallback?.url.absoluteString == (primaryAnswers ? lan : primary))
    }

    @MainActor @Test func alternatePairingRejectsMemberIdentityBeforeUsingTheToken() async throws {
        let (model, boxes) = try freshModel()
        let primary = "https://hub.example.com"
        let alt = "http://test-hub.local:18660"
        let link = try #require(PairingLink(link: Self.makePairLink(url: primary, hub: "hub-target", alt: [alt])))
        let clientCalls = Counter()
        let helloCalls = Counter()
        model.pairingInspectForTests = { candidate in
            guard candidate.url.absoluteString == alt else { return (.unreachable, nil) }
            return HubRoute.healthOutcome(status: 200,
                                          data: Data(#"{"ok":true,"hub_id":"hub-stranger","center":{"hub_id":"hub-target"}}"#.utf8),
                                          expectedHubID: candidate.hubID, allowCenter: candidate.allowCenter)
        }
        model.pairingClientForTests = { config in clientCalls.bump(); return APIClient(config: config) }
        model.pairingHelloForTests = { _ in helloCalls.bump(); return HubHello(hubID: "hub-target") }

        await #expect(throws: PairProbeError(outcome: .notYourHub)) {
            try await model.pair(link)
        }
        #expect(clientCalls.count == 0 && helloCalls.count == 0)
        #expect(model.registry.hubs.isEmpty && boxes[0].saved.isEmpty)
    }

    @MainActor @Test func alternatePairingRejectsUntrustedTLSBeforeUsingTheToken() async throws {
        let (model, boxes) = try freshModel()
        let primary = "https://hub.example.com"
        let alt = "https://test-hub.local:18662"
        let fingerprint = String(repeating: "A", count: 43)
        let expected = try #require(HubTLSPin(fingerprint))
        let link = try #require(PairingLink(link: Self.makePairLink(url: primary, hub: "hub-target", alt: [alt],
                                                                 fingerprint: fingerprint, tlsPort: 18662)))
        let clientCalls = Counter()
        let helloCalls = Counter()
        model.pairingInspectForTests = { candidate in
            guard candidate.url.absoluteString == alt else { return (.unreachable, nil) }
            #expect(candidate.config.spkiPin == expected)
            return (.untrusted, nil)
        }
        model.pairingClientForTests = { config in clientCalls.bump(); return APIClient(config: config) }
        model.pairingHelloForTests = { _ in helloCalls.bump(); return HubHello(hubID: "hub-target") }

        await #expect(throws: PairProbeError(outcome: .untrusted)) {
            try await model.pair(link)
        }
        #expect(clientCalls.count == 0 && helloCalls.count == 0)
        #expect(model.registry.hubs.isEmpty && boxes[0].saved.isEmpty)
    }

    @MainActor @Test func alternateRepairingPreservesManualAddressesAndTheirAccess() async throws {
        let (model, boxes) = try freshModel()
        let primary = "https://hub.example.com"
        let lan = "http://test-hub.local:18660"
        let manual = HubAddress(url: URL(string: "https://manual.example.com")!,
                                access: HubAccess(clientID: "manual-id.access", clientSecret: "manual-secret"))
        let oldAccess = HubAccess(clientID: "primary-id.access", clientSecret: "primary-secret")
        var existing = PairedHub(config: ServerConfig(url: URL(string: primary)!, token: "jd_old", access: oldAccess),
                                 hubID: "hub-target", deviceID: "dev_old")
        existing.addresses = [manual, HubAddress(url: URL(string: lan)!)]
        model.registry = HubRegistry(hubs: [existing])
        let link = try #require(PairingLink(link: Self.makePairLink(
            url: primary, token: "jp_new", hub: "hub-target", alt: [lan, "HTTPS://MANUAL.example.com:443/"]
        )))
        let destination = FakeHub(url: lan)
        destination.on("POST", "/api/v1/auth/tokens", json: #"{"id":"dev_new","token":"jd_new","role":"full"}"#)
        destination.on("GET", "/api/v1/machines", json: #"{"machines":[]}"#)
        model.pairingInspectForTests = { candidate in
            candidate.url.absoluteString == lan ? (.answers, .init(hubID: "hub-target")) : (.unreachable, nil)
        }
        model.pairingClientForTests = { config in
            #expect(config.url.absoluteString == lan && config.access == nil)
            var client = destination.client
            client.config = config
            return client
        }
        model.pairingHelloForTests = { _ in HubHello(hubID: "hub-target") }
        model.routeCheckForTests = { $0.url.absoluteString == lan ? .answers : .unreachable }

        try await model.pair(link)
        let paired = try #require(boxes[0].saved.last?.hubs.first)
        #expect(model.registry.hubs.count == 1 && paired.id == existing.id)
        #expect(paired.config.url.absoluteString == lan && paired.config.access == nil)
        #expect(paired.addresses == [manual, HubAddress(url: URL(string: primary)!, access: oldAccess)])
    }

    @MainActor @Test func legacyLinksWithoutAlternatesOrValidViaStayOnExistingPath() async throws {
        let legacyLinks = [
            Self.makePairLink(url: "https://hub.example.com", token: "jp_plain"),
            Self.makePairLink(url: "https://hub.example.com", token: "jp_hub_only", hub: "hub-center"),
            Self.makePairLink(url: "https://hub.example.com", token: "jp_via_no_hub", via: ["https://member.example.com"])
        ]
        for raw in legacyLinks {
            let (model, _) = try freshModel()
            let link = try #require(PairingLink(link: raw))
            #expect(!link.usesViaPairing)

            let probeCalls = Counter()
            let helloCalls = Counter()
            let hub = FakeHub(url: "https://hub.example.com")
            hub.on("GET", "/api/v1/machines", json: #"{"machines":[]}"#)
            hub.on("GET", "/api/v1/health", json: #"{"ok":true,"hub_id":"hub-legacy","hub_name":"旧 hub"}"#)
            model.pairingInspectForTests = { _ in probeCalls.bump(); return (.unreachable, nil) }
            model.pairingHelloForTests = { _ in helloCalls.bump(); return HubHello(hubID: "wrong") }
            model.pairingClientForTests = { config in
                var c = hub.client
                c.config = config
                return c
            }

            try await model.pair(link)
            #expect(probeCalls.count == 0, "legacy link must not run via/alt probes: \(raw)")
            #expect(helloCalls.count == 0, "legacy link must not run via hello gate: \(raw)")
            #expect(hub.sent("GET", "/api/v1/machines").count == 1)
            #expect(hub.sent("GET", "/api/v1/health").count == 1)
            #expect(model.registry.hubs.first?.config.url.absoluteString == "https://hub.example.com")
            #expect(model.registry.hubs.first?.hubID == "hub-legacy")
        }
    }

    @MainActor @Test func learningFromARelayKeepsBothRouteCandidates() async throws {
        let (model, _) = try freshModel()
        let centerURL = URL(string: "https://center.example.com")!
        let memberURL = URL(string: "https://member.example.com")!
        let paired = PairedHub(
            config: ServerConfig(url: centerURL, token: "jd_1"),
            group: "",
            hubID: "hub-center",
            hubName: "中心",
            deviceID: "dev_1",
            mesh: HubRoute.meshWithMember(nil, centerID: "hub-center", centerName: "中心",
                                          memberID: "hub-member", memberName: "成员", memberURL: memberURL)
        )
        model.registry = HubRegistry(hubs: [paired])
        model.buildLinks()
        let link = try #require(model.link(""))
        link.live.adoptRoute(ServerConfig(url: memberURL, token: "jd_1"))

        // A hello carrying the center's updated name (even if hello.mesh lacks memberURL) refreshes the name and keeps memberURL.
        model.learned(
            HubHello(hubID: "hub-center", hubName: "新中心",
                     mesh: [MeshHub(hubID: "hub-center", name: "新中心", online: true, center: true)]),
            group: ""
        )
        #expect(model.registry.hubs[0].hubName == "新中心")
        #expect(HubRoute.candidates(model.registry, group: "").map(\.url) == [centerURL, memberURL])

        #expect(link.live.currentConfig?.url == memberURL)
    }

    @MainActor @Test func singleAddressPairingPreservesSPKIPinAndNextAndAppliesWSHelloRotation() async throws {
        let (model, boxes) = try freshModel()
        let fpA = "43YZE9hfQiS_lt5Jcl-UeAT3jQvIioSjYYBWEGfG5wY"
        let fpB = "aAXjxfewbLJxAa-suB36yp9z_YhkdaS6yagRIamlOB0"
        let fpAttacker = "pFKJn0Cj7FqAz-MRi9q8lQnD7Q941dYssUoObAX7pSA"
        let pinA = try #require(HubTLSPin(fpA))
        let pinB = try #require(HubTLSPin(fpB))

        let raw = "persona://pair?url=https%3A%2F%2F192.0.2.10%3A18663&token=jp_single&fp=\(fpA)&fp_next=\(fpB)&tls=18663"
        let link = try #require(PairingLink(link: raw))
        #expect(!link.usesMultiAddressPairing)
        #expect(link.pairingPrimary.spkiPin == pinA)
        #expect(link.pairingPrimary.spkiPinNext == pinB)

        let hub = FakeHub(url: "https://192.0.2.10:18663")
        hub.on("GET", "/api/v1/machines", json: #"{"machines":[]}"#)
        hub.on("GET", "/api/v1/health", json: #"{"ok":true,"hub_id":"hub-direct","hub_name":"Direct"}"#)
        model.pairingClientForTests = { config in
            #expect(config.spkiPin == pinA)
            #expect(config.spkiPinNext == pinB)
            var client = hub.client
            client.config = config
            return client
        }

        try await model.pair(link)
        #expect(model.registry.hubs.first?.config.spkiPin == pinA)
        #expect(model.registry.hubs.first?.config.spkiPinNext == pinB)
        #expect(boxes[0].saved.last?.hubs.first?.config.spkiPin == pinA)

        // Add pinned secondary LAN address + unpinned reverse proxy + watch config to verify multi-address rotation.
        model.registry.hubs[0].addresses = [
            HubAddress(url: URL(string: "https://hub.local:18663")!, spkiPin: pinA, spkiPinNext: pinB),
            HubAddress(url: URL(string: "https://proxy.example.com")!)
        ]
        model.registry.hubs[0].watch = ServerConfig(url: URL(string: "https://192.0.2.10:18663")!, token: "jw_1", spkiPin: pinA, spkiPinNext: pinB)

        // Decode wsHello with fp & fp_next and verify cutover, surfaceCapabilitiesConfig lockstep, multi-address sync, and malformed/MITM refusal.
        let helloData = Data(#"{"type":"hello","hub_id":"hub-direct","fp":"\#(fpB)"}"#.utf8)
        guard case .hello(let cutoverHello)? = ServerEvent.decode(helloData) else {
            Issue.record("expected hello event")
            return
        }
        #expect(cutoverHello.fp == fpB && cutoverHello.fpNext == nil)
        let activeLink = try #require(model.link(""))
        activeLink.live.adoptRoute(model.registry.hubs[0].config)
        activeLink.received(HubHello(features: ["extension_widgets"], hubID: "hub-direct"))
        // Malformed non-empty fp_next must leave staged pinB intact.
        model.learned(HubHello(hubID: "hub-direct", fp: fpA, fpNext: "corrupt-pin"), group: "")
        #expect(model.registry.hubs[0].config.spkiPin == pinA && model.registry.hubs[0].config.spkiPinNext == pinB)

        model.learned(cutoverHello, group: "")
        #expect(model.registry.hubs[0].config.spkiPin == pinB)
        #expect(model.registry.hubs[0].config.spkiPinNext == nil)
        #expect(model.registry.hubs[0].watch?.spkiPin == pinB && model.registry.hubs[0].watch?.spkiPinNext == nil)
        #expect(model.registry.hubs[0].addresses?[0].spkiPin == pinB && model.registry.hubs[0].addresses?[0].spkiPinNext == nil)
        #expect(model.registry.hubs[0].addresses?[1].spkiPin == nil)
        #expect(activeLink.live.currentConfig?.spkiPin == pinB)
        #expect(activeLink.surfaceCapabilitiesConfig == activeLink.config)
        #expect(model.extensionSurfaceCapabilities[""] == ["extension_widgets"])

        // Unknown attacker fp must never overwrite pinned primary.
        model.learned(HubHello(hubID: "hub-direct", fp: fpAttacker), group: "")
        #expect(model.registry.hubs[0].config.spkiPin == pinB)
    }

    @Test func meshAndViaCandidatesPropagatePinsForDirectEndpointsOnly() throws {
        let fpA = "43YZE9hfQiS_lt5Jcl-UeAT3jQvIioSjYYBWEGfG5wY"
        let fpB = "aAXjxfewbLJxAa-suB36yp9z_YhkdaS6yagRIamlOB0"
        let pinA = try #require(HubTLSPin(fpA))
        let pinB = try #require(HubTLSPin(fpB))

        let link = try #require(PairingLink(link:
            "persona://pair?url=https%3A%2F%2Fcenter.example.com&token=jp_1&hub=hub-center&via=https%3A%2F%2Fproxy.example.com&via=https%3A%2F%2F203.0.113.10%3A18663&via_fp=&via_fp=\(fpA)&via_fp_next=&via_fp_next=\(fpB)"
        ))
        let pairCands = link.pairingCandidates()
        #expect(pairCands.first { $0.url.absoluteString == "https://proxy.example.com" }?.config.spkiPin == nil)
        let directVia = try #require(pairCands.first { $0.url.absoluteString == "https://203.0.113.10:18663" })
        #expect(directVia.config.spkiPin == pinA && directVia.config.spkiPinNext == pinB)

        let member = MeshHub(hubID: "hub-m1", name: "M1", online: true,
                             endpoints: ["https://member-proxy.example.com", "https://203.0.113.20:18663", "https://member.local:18663"],
                             center: false, tlsPort: 18663, fp: fpA, fpNext: fpB)
        let paired = PairedHub(config: ServerConfig(url: URL(string: "https://center.example.com")!, token: "jd_1"),
                               hubID: "hub-center", mesh: [member])
        let routeCands = HubRoute.candidates(HubRegistry(hubs: [paired]), group: "")
        #expect(routeCands.first { $0.url.absoluteString == "https://member-proxy.example.com" }?.config.spkiPin == nil)
        #expect(routeCands.first { $0.url.absoluteString == "https://203.0.113.20:18663" }?.config.spkiPin == pinA)
        #expect(routeCands.first { $0.url.absoluteString == "https://203.0.113.20:18663" }?.config.spkiPinNext == pinB)
        #expect(routeCands.first { $0.url.absoluteString == "https://member.local:18663" }?.config.spkiPin == pinA)

        // Extension surface export preserves both pins.
        let exported = ExtensionSurfaceSync.export(
            ["": ServerConfig(url: URL(string: "https://192.0.2.10:18663")!, token: "jd_1", spkiPin: pinA, spkiPinNext: pinB)],
            names: ["": "Direct"]
        )
        #expect(exported[""]?.spkiPin == pinA.spki)
        #expect(exported[""]?.spkiPinNext == pinB.spki)
    }
}

private final class HubRegistryBox: @unchecked Sendable {
    var saved: [HubRegistry] = []
}

private final class StringLog: @unchecked Sendable {
    private let lock = NSLock()
    private var _items: [String] = []
    var items: [String] { lock.withLock { _items } }
    func add(_ value: String) { lock.withLock { _items.append(value) } }
}
