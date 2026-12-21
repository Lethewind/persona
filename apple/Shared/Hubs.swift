import Foundation
import PersonaWire

// Several hubs on one device (docs/protocol/multi-hub.md, docs/archive/operations/plan-hub-mesh.md 4). Every hub paired is kept with its own
// credential; hubs that know each other (the `mesh` of their hello) form a group, reached over one connection; groups
// that do not are shown side by side. The default group ("") is the one the old single pairing migrates into (or the
// first one paired): while it is the only group, every key, path and screen is what it was before.

/// One hub of a group as its hello lists it (`mesh.hubs`, docs/archive/operations/plan-hub-mesh.md 2.6).
nonisolated struct MeshHub: Codable, Hashable, Sendable {
    var hubID: String
    var name: String?
    var online: Bool?
    var isSelf: Bool?
    var endpoints: [String]?
    var tlsPort: Int?
    var fp: String?
    var fpNext: String?
    /// The group's center (docs/archive/operations/plan-hub-center.md 5): the hub that serves the apps; the others pass requests on to it.
    /// nil from hubs before the single center.
    var center: Bool?

    enum CodingKeys: String, CodingKey {
        case name, online, endpoints, fp, center
        case hubID = "hub_id", isSelf = "self", tlsPort = "tls_port", fpNext = "fp_next"
    }

    init(hubID: String, name: String? = nil, online: Bool? = nil, isSelf: Bool? = nil, endpoints: [String]? = nil,
         center: Bool? = nil, tlsPort: Int? = nil, fp: String? = nil, fpNext: String? = nil) {
        self.hubID = hubID
        self.name = name
        self.online = online
        self.isSelf = isSelf
        self.endpoints = endpoints
        self.center = center
        self.tlsPort = tlsPort
        self.fp = fp
        self.fpNext = fpNext
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        hubID = try c.decode(String.self, forKey: .hubID)
        name = try? c.decodeIfPresent(String.self, forKey: .name)
        online = try? c.decodeIfPresent(Bool.self, forKey: .online)
        isSelf = try? c.decodeIfPresent(Bool.self, forKey: .isSelf)
        endpoints = try? c.decodeIfPresent([String].self, forKey: .endpoints)
        tlsPort = try? c.decodeIfPresent(Int.self, forKey: .tlsPort)
        fp = try? c.decodeIfPresent(String.self, forKey: .fp)
        fpNext = try? c.decodeIfPresent(String.self, forKey: .fpNext)
        center = try? c.decodeIfPresent(Bool.self, forKey: .center)
    }
}

/// Who the hub at the other end of a socket is (its hello): id, name and the group it is in (docs/protocol/multi-hub.md), and
/// its build and protocol for the compatibility notices (docs/operations/hub-update.md「Compatibility」).
nonisolated struct HubHello: Hashable, Sendable {
    var features: [String] = []
    var hubID: String?
    var hubName: String?
    /// nil from hubs before the mesh (or a hello without authentication).
    var mesh: [MeshHub]?
    var channel: String?
    var build: Int64?
    var protocolVersion: Int?
    var minAppBuild: Int?
    var minClientProtocol: Int? = nil
    /// The address the hub's own links use (hub.json `public_url`, #2696); nil when not set or from an older hub.
    var publicURL: URL?
    /// The send receipts this hello vouches for (`SendReceiptTrust`): none from hubs before them. Only how the hello
    /// carries them to `LiveConnection.receiptTrust`: a kept hello is the last socket's word, through a drop too, so
    /// nothing decides from it whether receipts can come now.
    var sendReceipts = SendReceiptTrust.untrusted
    /// The pictures a message may carry (`image_limits`, #12973); nil from hubs before them, which take the standard ones.
    var imageLimits: ImageLimitsTable?
    /// True when the authenticated socket credential is read-only (`wsHello.read_only`); defaults false on older hubs.
    var readOnly: Bool = false
    var uiPlacementsOwner: UIPlacementOwnerRef?
    var fp: String? = nil
    var fpNext: String? = nil
}

/// One hub this device paired with: its address, this device's credential there, and what the app learned about it.
nonisolated struct PairedHub: Codable, Hashable, Sendable, Identifiable {
    /// The app's own id for the pairing (stable; the hub's `hub_id` is only known once it answered).
    var id: String
    var config: ServerConfig
    /// The group it is in ("" = the default group).
    var group: String = ""
    var hubID: String?
    /// What the hub calls itself (`hub_name`).
    var hubName: String?
    /// This device's own token id there (`POST /auth/tokens`); nil while it still uses the pairing token.
    var deviceID: String?
    /// The watch's answer-only credential there.
    var watch: ServerConfig?
    /// The watch's own issued token id, used only to report its complication configurations.
    var watchDeviceID: String? = nil
    /// The hubs its last hello listed in its group (itself included).
    var mesh: [MeshHub]?
    var addedAt: Date = .now
    /// Its SSH tunnel, when the user set one up (docs/operations/network.md「Connecting to hub through SSH」).
    var ssh: SSHRoute?
    /// Its in-app tunnel, when the hub has one (docs/operations/network.md「Connecting to hub through an in-app tunnel」).
    var inAppTunnel: InAppTunnelRoute?
    /// Its local SOCKS5 proxy, when the user set one up (docs/operations/network.md "Connecting to hub through a local
    /// SOCKS5 proxy").
    var localProxy: LocalProxyRoute?
    /// SHA-256 (hex) of the pairing token `deviceID`'s token was traded for: the same pairing link handled again (scanned
    /// twice, opened from the camera too) keeps the device's token instead of going back to one the hub drops (#2766).
    var tradedPairing: String?
    /// Other addresses of the same hub from pairing or Settings › hub › Addresses (docs/operations/network.md
    /// "Client-added candidates"), in the order to try after the paired one. nil in pairings saved before them.
    var addresses: [HubAddress]?
    /// Only pairing supplied the address order. Older records did not distinguish discovery from a user edit.
    var automaticAddresses: Bool?

    init(id: String = PairedHub.newID(), config: ServerConfig, group: String = "", hubID: String? = nil, hubName: String? = nil,
         deviceID: String? = nil, watch: ServerConfig? = nil, mesh: [MeshHub]? = nil, addedAt: Date = .now) {
        self.id = id
        self.config = config
        self.group = group
        self.hubID = hubID
        self.hubName = hubName
        self.deviceID = deviceID
        self.watch = watch
        self.mesh = mesh
        self.addedAt = addedAt
    }

    static func newID() -> String { "h" + String(UUID().uuidString.replacingOccurrences(of: "-", with: "").prefix(10)).lowercased() }

    /// The hub's name, else its host.
    var displayName: String {
        if let n = hubName?.trimmingCharacters(in: .whitespacesAndNewlines), !n.isEmpty { return n }
        return config.url.host() ?? config.url.absoluteString
    }

    /// Whether this hub's hello lists `other` in its group.
    func lists(_ other: PairedHub) -> Bool {
        guard let id = other.hubID, !id.isEmpty, id != hubID else { return false }
        return mesh?.contains { $0.hubID == id } == true
    }

    /// Every address of the hub in the order to try: the paired one, then the added ones, each with this device's
    /// credential and only its own Cloudflare Access token.
    var configs: [ServerConfig] {
        [config] + (addresses ?? []).map {
            ServerConfig(url: $0.url, token: config.token, access: $0.access, spkiPin: $0.spkiPin, spkiPinNext: $0.spkiPinNext)
        }
    }

    /// Keep the saved order and access settings when a pairing link advertises an address already on the device.
    mutating func mergePairingAddresses(_ direct: [ServerConfig]) {
        let mayUseAutomaticOrder = addresses?.isEmpty != false || automaticAddresses == true
        var seen = Set([HubAddressInput.key(config.url)])
        var merged: [HubAddress] = []
        for var address in addresses ?? [] where seen.insert(HubAddressInput.key(address.url)).inserted {
            if let candidate = direct.first(where: { HubAddressInput.key($0.url) == HubAddressInput.key(address.url) }) {
                address.access = address.access ?? candidate.access
                if let pin = candidate.spkiPin {
                    address.spkiPin = pin
                    address.spkiPinNext = candidate.spkiPinNext
                }
            }
            merged.append(address)
        }
        for candidate in direct where seen.insert(HubAddressInput.key(candidate.url)).inserted {
            merged.append(HubAddress(url: HubAddressInput.normalized(candidate.url), access: candidate.access,
                                     spkiPin: candidate.spkiPin, spkiPinNext: candidate.spkiPinNext))
        }
        addresses = merged.isEmpty ? nil : merged
        automaticAddresses = !merged.isEmpty && mayUseAutomaticOrder ? true : nil
    }

    /// Applies an authenticated `wsHello` SPKI rotation announcement across every pinned endpoint of this hub.
    mutating func applyPinRotation(fp: String?, fpNext: String?) {
        if let current = config.spkiPinSet {
            let rotated = current.applyingAnnouncement(fp: fp, fpNext: fpNext)
            if rotated != current {
                config.spkiPin = HubTLSPin(rotated.primary)
                config.spkiPinNext = rotated.next.map(HubTLSPin.init)
                if var w = watch, CloudflareAccess.sameOrigin(w.url, config.url) {
                    w.spkiPin = config.spkiPin
                    w.spkiPinNext = config.spkiPinNext
                    watch = w
                }
            }
        }
        guard var list = addresses else { return }
        var changed = false
        for idx in list.indices {
            guard let primary = list[idx].spkiPin else { continue }
            let current = SPKIPinSet(primary: primary.spki, next: list[idx].spkiPinNext?.spki)
            let rotated = current.applyingAnnouncement(fp: fp, fpNext: fpNext)
            if rotated != current {
                list[idx].spkiPin = HubTLSPin(rotated.primary)
                list[idx].spkiPinNext = rotated.next.map(HubTLSPin.init)
                changed = true
            }
        }
        if changed { addresses = list }
    }
}

/// An additional address, with credentials or a TLS pin scoped to that address.
nonisolated struct HubAddress: Codable, Hashable, Sendable {
    var url: URL
    var access: HubAccess?
    var spkiPin: HubTLSPin? = nil
    var spkiPinNext: HubTLSPin? = nil
}

/// What Settings › hub › Addresses makes of the text typed (docs/operations/network.md "Client-added candidates"). Text
/// without a scheme gets `https://` in front, a bare IP or `localhost` too: `http://` only when typed.
nonisolated enum HubAddressInput: Equatable, Sendable {
    /// Nothing typed.
    case empty
    /// The address that would be added.
    case ready(URL)
    /// A scheme other than http or https, such as `ftp://`.
    case unsupportedScheme
    /// Not an address, even with `https://` in front.
    case invalid
    /// The hub has this address already, paired or added.
    case duplicate(URL)

    /// [existing]: the hub's addresses so far, the paired one included.
    init(_ text: String, existing: [URL]) {
        let typed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !typed.isEmpty else { self = .empty; return }
        guard !typed.contains(where: \.isWhitespace) else { self = .invalid; return }
        var full = typed.contains("://") ? typed : "https://" + typed
        if full.hasSuffix("/") { full.removeLast() }
        guard let parts = URLComponents(string: full), let scheme = parts.scheme?.lowercased() else { self = .invalid; return }
        guard scheme == "http" || scheme == "https" else { self = .unsupportedScheme; return }
        guard let url = Self.validURL(full),
              HubAddressScope.allowsAddedAddress(url),
              let key = Self.key(url) else { self = .invalid; return }
        self = existing.contains { Self.key($0) == key } ? .duplicate(url) : .ready(url)
    }

    static func validURL(_ text: String) -> URL? {
        guard text.utf8.count <= 2048,
              !text.contains(where: \.isWhitespace),
              let parts = URLComponents(string: text),
              parts.user == nil, parts.password == nil, parts.query == nil, parts.fragment == nil,
              let host = parts.host, !host.isEmpty, !host.utf8.contains(where: { $0 <= 32 || $0 == 127 }),
              parts.port.map({ (1...65535).contains($0) }) ?? true
        else { return nil }
        return parts.url
    }

    static func normalized(_ url: URL) -> URL {
        guard var parts = URLComponents(url: url, resolvingAgainstBaseURL: false) else { return url }
        parts.scheme = parts.scheme?.lowercased()
        parts.percentEncodedHost = parts.percentEncodedHost?.lowercased()
        var path = parts.percentEncodedPath
        while path.hasSuffix("/") { path.removeLast() }
        parts.percentEncodedPath = path
        return parts.url ?? url
    }

    /// The same address however it is written: scheme and host in any case, the default port written or not, a
    /// trailing `/` or none.
    static func key(_ url: URL) -> String? {
        guard let parts = URLComponents(url: url, resolvingAgainstBaseURL: false), let scheme = parts.scheme?.lowercased(),
              let host = parts.host?.lowercased(), !host.isEmpty else { return nil }
        let port = parts.port ?? (scheme == "https" ? 443 : 80)
        var path = parts.percentEncodedPath
        while path.hasSuffix("/") { path.removeLast() }
        return "\(scheme)://\(host):\(port)\(path)"
    }
}

/// Every hub paired, in the order they were paired, and the names the user gave the groups. Kept in the keychain
/// (the credentials are in it).
nonisolated struct HubRegistry: Codable, Hashable, Sendable {
    var hubs: [PairedHub] = []
    /// group id → the name the user gave it (Settings › hub › Rename).
    var groupNames: [String: String] = [:]

    /// The groups, in the order their first hub was paired; the default group first when there is one.
    var groups: [String] {
        var seen = Set<String>(), out: [String] = []
        for h in hubs where seen.insert(h.group).inserted { out.append(h.group) }
        if let i = out.firstIndex(of: ""), i > 0 { out.insert(out.remove(at: i), at: 0) }
        return out
    }

    func members(_ group: String) -> [PairedHub] { hubs.filter { $0.group == group } }

    /// The hub of a group whose credential the app uses first: the first one paired.
    func primary(_ group: String) -> PairedHub? { hubs.first { $0.group == group } }

    /// What the watch may use (#1185): each group's answer-only watch credential at its first hub, and the groups that
    /// have none yet. Never this device's own credential in its place: that one opens everything.
    func watchCredentials() -> (configs: [String: ServerConfig], missing: [String]) {
        var configs: [String: ServerConfig] = [:], missing: [String] = []
        for g in groups {
            guard let hub = primary(g), var w = hub.watch else { missing.append(g); continue }
            // The hub's Cloudflare Access token as it is now (set or cleared since the watch's token was issued), for the
            // same hub's address only.
            w.access = CloudflareAccess.sameOrigin(w.url, hub.config.url) ? hub.config.access : nil
            if CloudflareAccess.sameOrigin(w.url, hub.config.url) {
                w.spkiPin = hub.config.spkiPin
                w.spkiPinNext = hub.config.spkiPinNext
            }
            configs[g] = w
        }
        return (configs, missing)
    }

    /// What the group is called: the user's name for it, else its first hub's name.
    func name(_ group: String) -> String {
        if let n = groupNames[group]?.trimmingCharacters(in: .whitespacesAndNewlines), !n.isEmpty { return n }
        return primary(group)?.displayName ?? "hub"
    }

    /// The group a hub (by its hub_id) belongs to: paired itself, or listed in a paired hub's mesh.
    func group(hubID: String) -> String? {
        if let h = hubs.first(where: { $0.hubID == hubID }) { return h.group }
        return hubs.first { $0.mesh?.contains { $0.hubID == hubID } == true }?.group
    }

    /// A fresh group id: the default group's for the first hub paired, else a random one (never "|" or "/": keys use
    /// them). The default group gone, the others stay as they are and no later group takes its place
    /// (docs/archive/operations/plan-hub-mesh.md 4: no new primary group is promoted).
    func newGroupID() -> String {
        if hubs.isEmpty { return "" }
        let used = Set(hubs.map(\.group))
        while true {
            let id = "g" + String(UUID().uuidString.replacingOccurrences(of: "-", with: "").prefix(8)).lowercased()
            if !used.contains(id) { return id }
        }
    }
}

/// Which paired hubs belong together (docs/protocol/multi-hub.md「Grouping」). Pure, so the tests drive it.
nonisolated enum HubGrouping {
    /// Groups the hubs by what their hellos list: two paired hubs are in one group when either lists the other, and
    /// so is everything connected to them. Group ids stay what they were: a merged group keeps the id of its
    /// earliest-paired hub's group; a split keeps the id with the part holding its earliest hub, the other parts get
    /// another member's old id that is free, else a new one. Order is kept.
    static func regroup(_ registry: HubRegistry) -> HubRegistry {
        let hubs = registry.hubs
        guard hubs.count > 1 else { return registry }
        // Union-find over "lists" in either direction.
        var parent = Array(hubs.indices)
        func find(_ i: Int) -> Int {
            var i = i
            while parent[i] != i { parent[i] = parent[parent[i]]; i = parent[i] }
            return i
        }
        for i in hubs.indices {
            for j in hubs.indices where j > i && (hubs[i].lists(hubs[j]) || hubs[j].lists(hubs[i]) || sameHub(hubs[i], hubs[j])) {
                let a = find(i), b = find(j)
                if a != b { parent[max(a, b)] = min(a, b) }
            }
        }
        // Components in the order of their earliest hub (the root is the smallest index).
        var components: [Int: [Int]] = [:]
        for i in hubs.indices { components[find(i), default: []].append(i) }
        let roots = components.keys.sorted()
        var out = registry
        var claimed = Set<String>()
        var pending: [Int] = []
        for root in roots {
            let wanted = hubs[root].group
            if claimed.insert(wanted).inserted {
                for i in components[root]! { out.hubs[i].group = wanted }
            } else {
                pending.append(root)
            }
        }
        // Split-off parts: one of their own old ids that is still free, else a new one.
        for root in pending {
            let members = components[root]!
            let free = members.map { hubs[$0].group }.first { !claimed.contains($0) }
            let id = free ?? freshID(avoiding: claimed.union(hubs.map(\.group)))
            claimed.insert(id)
            for i in members { out.hubs[i].group = id }
        }
        // Names of groups that no longer exist go with them.
        let groups = Set(out.hubs.map(\.group))
        out.groupNames = out.groupNames.filter { groups.contains($0.key) }
        return out
    }

    /// Two pairings of the same hub (paired twice): one group.
    private static func sameHub(_ a: PairedHub, _ b: PairedHub) -> Bool {
        guard let x = a.hubID, !x.isEmpty else { return false }
        return x == b.hubID
    }

    private static func freshID(avoiding used: Set<String>) -> String {
        while true {
            let id = "g" + String(UUID().uuidString.replacingOccurrences(of: "-", with: "").prefix(8)).lowercased()
            if !used.contains(id) { return id }
        }
    }
}

/// A parsed `persona://pair?…` link, keeping its target `hub` id and candidate addresses (`alt`, `via`) alongside
/// `ServerConfig` (#19592).
nonisolated struct PairingLink: Hashable, Sendable {
    static let maxAltCandidates = 8
    static let maxViaCandidates = 8

    #if DEBUG
    static let defaultAllowDebugLoopbackHTTP = true
    #else
    static let defaultAllowDebugLoopbackHTTP = false
    #endif

    var config: ServerConfig
    /// The target hub's `hub_id` from the link's `hub=` query parameter, if present and non-empty.
    var hubID: String?
    /// Alternate addresses for the target hub (`alt=`), validated, deduplicated, and capped.
    var alt: [URL] = []
    /// Member hub relay addresses (`via=`), validated (`https` only; loopback `http` in DEBUG), deduplicated, and capped.
    var via: [URL] = []
    private var fingerprint: HubTLSPin?
    private var fingerprintNext: HubTLSPin?
    private var tlsPort: Int?
    private var viaPins: [URL: SPKIPinSet] = [:]

    /// True only when the link carries both a target `hub` id and at least one accepted `via` member address.
    var usesViaPairing: Bool {
        guard let hubID, !hubID.isEmpty else { return false }
        return !via.isEmpty
    }

    var usesMultiAddressPairing: Bool { !alt.isEmpty || usesViaPairing }

    init(config: ServerConfig, hubID: String? = nil, alt: [URL] = [], via: [URL] = []) {
        let trimmed = hubID?.trimmingCharacters(in: .whitespacesAndNewlines)
        self.config = config
        self.hubID = trimmed?.isEmpty == false ? trimmed : nil
        self.alt = alt
        self.via = via
    }

    init?(link: String, allowDebugLoopbackHTTP: Bool = defaultAllowDebugLoopbackHTTP) {
        let trimmed = link.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let config = ServerConfig(pairURL: trimmed),
              let comps = URLComponents(string: trimmed)
        else { return nil }
        let items = comps.queryItems ?? []
        let rawHub = items.first(where: { $0.name == "hub" })?.value?.trimmingCharacters(in: .whitespacesAndNewlines)
        let hubID = rawHub?.isEmpty == false ? rawHub : nil

        var seen = Set<String>()
        if let primaryKey = Self.dedupeKey(config.url) { seen.insert(primaryKey) }

        var alt: [URL] = []
        for item in items where item.name == "alt" {
            if alt.count >= Self.maxAltCandidates { break }
            guard let raw = item.value,
                  let candidate = HubAddressInput.validURL(raw.trimmingCharacters(in: .whitespacesAndNewlines)),
                  Self.allowsCandidate(candidate, allowLANHTTP: true, allowDebugLoopbackHTTP: allowDebugLoopbackHTTP),
                  let key = Self.dedupeKey(candidate),
                  seen.insert(key).inserted
            else { continue }
            alt.append(HubAddressInput.normalized(candidate))
        }

        let rawVia = items.filter { $0.name == "via" }.map { $0.value ?? "" }
        let rawViaFP = items.filter { $0.name == "via_fp" }.map { $0.value ?? "" }
        let rawViaFPNext = items.filter { $0.name == "via_fp_next" }.map { $0.value ?? "" }
        var via: [URL] = []
        var viaPins: [URL: SPKIPinSet] = [:]
        for (index, raw) in rawVia.enumerated() {
            if via.count >= Self.maxViaCandidates { break }
            guard let candidate = HubAddressInput.validURL(raw.trimmingCharacters(in: .whitespacesAndNewlines)),
                  Self.allowsCandidate(candidate, allowLANHTTP: false, allowDebugLoopbackHTTP: allowDebugLoopbackHTTP),
                  let key = Self.dedupeKey(candidate),
                  seen.insert(key).inserted
            else { continue }
            let normalized = HubAddressInput.normalized(candidate)
            via.append(normalized)
            if normalized.scheme?.lowercased() == "https",
               index < rawViaFP.count,
               let primary = SPKIPin(base64URL: rawViaFP[index]) {
                let next = index < rawViaFPNext.count ? SPKIPin(base64URL: rawViaFPNext[index]) : nil
                viaPins[normalized] = SPKIPinSet(primary: primary, next: next)
            }
        }

        self.config = config
        self.hubID = hubID
        self.alt = alt
        self.via = via
        self.viaPins = viaPins
        let fp = items.first(where: { $0.name == "fp" })?.value.flatMap(HubTLSPin.init)
        let fpNext = items.first(where: { $0.name == "fp_next" })?.value.flatMap(HubTLSPin.init)
        fingerprint = fp
        fingerprintNext = (fp != nil && fpNext != fp) ? fpNext : nil
        tlsPort = items.first(where: { $0.name == "tls" })?.value.flatMap(Int.init).flatMap { (1...65535).contains($0) ? $0 : nil }
    }

    var pairingPrimary: ServerConfig {
        var primary = config
        if let pin = pinSet(for: primary.url, isPrimary: true) {
            primary.spkiPin = HubTLSPin(pin.primary)
            primary.spkiPinNext = pin.next.map(HubTLSPin.init)
        }
        return primary
    }

    /// Direct addresses check `hub_id`. With a relay list the probe may also accept `center.hub_id` (#19592).
    /// The primary is preferred, followed by other direct addresses and then the relays.
    func pairingCandidates() -> [HubRoute.Candidate] {
        var out: [HubRoute.Candidate] = [
            HubRoute.Candidate(config: pairingPrimary, hub: nil, center: true, address: 0, hubID: hubID, allowCenter: usesViaPairing)
        ]
        for (i, u) in alt.enumerated() {
            let access = CloudflareAccess.sameOrigin(u, config.url) ? config.access : nil
            let pins = pinSet(for: u, isPrimary: false)
            out.append(HubRoute.Candidate(config: ServerConfig(url: u, token: config.token, access: access,
                                                               spkiPin: pins.map { HubTLSPin($0.primary) },
                                                               spkiPinNext: pins?.next.map(HubTLSPin.init)),
                                          hub: nil, center: true, address: i + 1, hubID: hubID, allowCenter: usesViaPairing))
        }
        for u in usesViaPairing ? via : [] {
            let access = CloudflareAccess.sameOrigin(u, config.url) ? config.access : nil
            let pins = viaPins[u]
            out.append(HubRoute.Candidate(config: ServerConfig(url: u, token: config.token, access: access,
                                                               spkiPin: pins.map { HubTLSPin($0.primary) },
                                                               spkiPinNext: pins?.next.map(HubTLSPin.init)),
                                          hub: nil, center: false, address: 0, hubID: hubID, allowCenter: true))
        }
        return out
    }

    private static func dedupeKey(_ url: URL) -> String? {
        HubAddressInput.key(url) ?? HubRoute.key(url)
    }

    private static func allowsCandidate(_ url: URL, allowLANHTTP: Bool, allowDebugLoopbackHTTP: Bool) -> Bool {
        let scheme = url.scheme?.lowercased()
        if HubAddressScope.isLoopback(url) { return scheme == "http" && allowDebugLoopbackHTTP }
        return (scheme == "https" || allowLANHTTP) && HubAddressScope.allowsAddedAddress(url)
    }

    /// The hub's own listener uses `fp` / `fp_next`. Reverse proxies and unpinned members use system trust.
    private func pinSet(for url: URL, isPrimary: Bool) -> SPKIPinSet? {
        guard let fingerprint,
              HubTLSPin.applies(to: url, tlsPort: tlsPort, fallbackWhenNoPort: isPrimary && !usesMultiAddressPairing) else { return nil }
        return SPKIPinSet(primary: fingerprint.spki, next: fingerprintNext?.spki)
    }
}

/// Pairing health probe or hello identity verification failed before saving (#19592).
nonisolated struct PairProbeError: Error, Equatable, Sendable {
    var outcome: HubOutcome
}

/// Where a group's connection may go (docs/protocol/multi-hub.md「Connections and routing」): every paired hub of the group with its own
/// credential, then the addresses the group's hellos list for hubs not paired here, with the group's first credential
/// (credentials work on every hub of a group). The center and paired address lead the default probe order until this
/// client has measured the routes. A user-ordered address list keeps its configured priority.
nonisolated enum HubRoute {
    struct Candidate: Hashable, Sendable {
        var config: ServerConfig
        /// The paired hub it is, nil for an address only the mesh gave.
        var hub: String?
        /// It is the group's center (`mesh.hubs[].center`).
        var center = false
        /// Its place among its hub's addresses (`PairedHub.configs`): 0 the paired one, then the added ones in order.
        var address = 0
        /// The expected health identity, if the client has one for this probe.
        var hubID: String?
        /// Also accept a member hub whose `/api/v1/health` names `hubID` under `center.hub_id` (#19592).
        /// Used for pairing relays and for a retained relay whose own ID is unknown.
        var allowCenter = false
        /// The group's configured order takes priority over RTT.
        var manualOrder = false

        var url: URL { config.url }
        /// Lower is preferred: the center, then a hub's earlier addresses.
        var rank: (Int, Int) { (center ? 0 : 1, address) }
    }

    /// What `GET /api/v1/health` reported about the hub that answered (#19592).
    struct HealthIdentity: Hashable, Sendable {
        var hubID: String?
        var hubName: String?
        var centerHubID: String?
    }

    /// The group's center as its hellos say (nil: a hub before the single center, or no mesh).
    static func centerID(_ registry: HubRegistry, group: String) -> String? {
        registry.members(group).lazy.compactMap { $0.mesh?.first(where: { $0.center == true })?.hubID }.first
    }

    static func candidates(_ registry: HubRegistry, group: String) -> [Candidate] {
        let members = registry.members(group)
        guard let primary = members.first else { return [] }
        let center = centerID(registry, group: group)
        var out: [Candidate] = []
        var seen = Set<String>()
        func add(_ c: Candidate) {
            let key = c.config.url.absoluteString.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
            if seen.insert(key).inserted { out.append(c) }
        }
        for h in members {
            let manual = h.addresses?.isEmpty == false && h.automaticAddresses != true
            for (i, config) in h.configs.enumerated() {
                add(Candidate(config: config, hub: h.id, center: center != nil && h.hubID == center,
                              address: i, hubID: i > 0 ? h.hubID : nil, manualOrder: manual))
            }
        }
        let paired = Set(members.compactMap(\.hubID))
        for h in members {
            for m in h.mesh ?? [] where !paired.contains(m.hubID) && m.online != false {
                let memberPin = m.fp.flatMap(HubTLSPin.init)
                let memberPinNext = memberPin != nil ? m.fpNext.flatMap(HubTLSPin.init) : nil
                for e in m.endpoints ?? [] {
                    guard let url = URL(string: e), url.scheme == "http" || url.scheme == "https" else { continue }
                    let via = m.hubID == "via-" + key(url)
                    let usePin = memberPin != nil && HubTLSPin.applies(to: url, tlsPort: m.tlsPort)
                    add(Candidate(config: ServerConfig(url: url, token: primary.config.token,
                                                       spkiPin: usePin ? memberPin : nil,
                                                       spkiPinNext: usePin ? memberPinNext : nil),
                                  hub: nil, center: m.hubID == center, hubID: via ? center : m.hubID, allowCenter: via))
                }
            }
        }
        if out.count > 1, !usesManualOrder(out) {
            let identities = Dictionary(members.map { ($0.id, $0.hubID) }, uniquingKeysWith: { first, _ in first })
            for i in out.indices where out[i].address == 0 && out[i].hubID == nil {
                if let id = out[i].hub { out[i].hubID = identities[id] ?? nil }
            }
        }
        // The center first (also the one taken when nobody answers); otherwise the order above.
        return out.filter(\.center) + out.filter { !$0.center }
    }

    typealias Probe = @Sendable (Candidate) async -> Bool
    /// A probe that says what the try came to (#11390), not only whether the candidate passed.
    typealias Check = @Sendable (Candidate) async -> HubOutcome
    /// A probe that also returns the hub identity parsed from `/api/v1/health` (#19592).
    typealias Inspect = @Sendable (Candidate) async -> (outcome: HubOutcome, identity: HealthIdentity?)
    typealias Selection = (winner: Candidate?, identity: HealthIdentity?, tried: [Tried])

    /// One candidate's part in an attempt: what its probe came to and when (`at`: when the attempt learned it, for a
    /// probe the picker cut short the moment it stopped waiting).
    struct Tried: Hashable, Sendable {
        var candidate: Candidate
        var outcome: HubOutcome
        var at: Date
        var rtt: Duration?
    }

    /// Preserve the priority wait for explicit ordering and pairing's direct-before-via policy.
    static let priorityGrace: Duration = .milliseconds(1500)
    static let stagger: Duration = .milliseconds(200)
    /// How often a foreground socket checks the other routes.
    static let centerRecheck: Duration = .seconds(300)

    static func usesManualOrder(_ candidates: [Candidate]) -> Bool { candidates.contains(where: \.manualOrder) }

    /// Selects a healthy address, or the configured first address for the socket's own retries. One address needs no probe.
    static func pick(_ candidates: [Candidate], grace: Duration = priorityGrace, probe: @escaping Probe = healthProbe) async -> Candidate? {
        guard candidates.count > 1 else { return candidates.first }
        return await answering(candidates, grace: grace, probe: probe) ?? candidates.first
    }

    /// `pick`, but nil when none answers, and a single candidate is asked too: whether the group can be reached
    /// directly at all (its SSH tunnel is the way when not, docs/operations/network.md「Connecting to hub through SSH」).
    static func answering(_ candidates: [Candidate], grace: Duration = priorityGrace, probe: @escaping Probe = healthProbe) async -> Candidate? {
        await answeringTried(candidates, grace: grace, check: { await probe($0) ? .answers : .unreachable }).winner
    }

    /// `pick` with what each candidate's probe came to: the same choice, at the same moment.
    static func pickTried(_ candidates: [Candidate], grace: Duration = priorityGrace,
                          check: @escaping Check = healthCheck) async -> (picked: Candidate?, tried: [Tried]) {
        guard candidates.count > 1 else { return (candidates.first, []) }
        let r = await answeringTried(candidates, grace: grace, check: check)
        return (r.winner ?? candidates.first, r.tried)
    }

    /// `answering` with what each candidate's probe came to.
    static func answeringTried<C: Clock>(_ candidates: [Candidate], grace: Duration = priorityGrace,
                                         clock: C = ContinuousClock(), check: @escaping Check = healthCheck)
        async -> (winner: Candidate?, tried: [Tried]) where C.Duration == Duration {
        if usesManualOrder(candidates) {
            let r = await priorityRace(candidates, grace: grace, clock: clock, inspect: { (await check($0), nil) })
            return (r.winner, r.tried)
        }
        let r = await rttRace(candidates, clock: clock, inspect: { (await check($0), nil) })
        return (Task.isCancelled ? nil : r.winner, settled(r.tried, among: candidates))
    }

    private enum RaceEvent<I: InstantProtocol>: Sendable {
        case checked(Int, Tried, HealthIdentity?, I)
        case startNext(after: Int)
        case comparisonEnded
    }

    private enum PriorityAnswer: Sendable {
        case done(Int, HubOutcome, HealthIdentity?)
        case graceOver
    }

    private enum PairingAnswer: Sendable {
        case direct(Selection)
        case relay(Selection)
        case graceOver
    }

    /// A miss advances the latest probe immediately. Once an address answers, only probes already running
    /// can compete, and only within the comparison window.
    private static func rttRace<C: Clock>(_ candidates: [Candidate], clock: C, inspect: @escaping Inspect)
        async -> Selection where C.Duration == Duration {
        guard !candidates.isEmpty else { return (nil, nil, []) }
        return await withTaskGroup(of: RaceEvent<C.Instant>.self) { group in
            var next = 0
            var pending = 0
            var tried: [Int: Tried] = [:]
            var best: Tried?
            var identity: HealthIdentity?
            var compareUntil: C.Instant?

            func startNext() {
                let index = next, candidate = candidates[index], started = clock.now
                next += 1
                pending += 1
                group.addTask {
                    let start = clock.now
                    let (outcome, identity) = await inspect(candidate)
                    let end = clock.now
                    let rtt = outcome == .answers ? start.duration(to: end) : nil
                    return .checked(index, Tried(candidate: candidate, outcome: outcome, at: Date(), rtt: rtt), identity, end)
                }
                if next < candidates.count {
                    group.addTask {
                        try? await clock.sleep(until: started.advanced(by: stagger), tolerance: .zero)
                        return .startNext(after: index)
                    }
                }
            }

            startNext()
            race: while let event = await group.next(), !Task.isCancelled {
                switch event {
                case .startNext(let index):
                    if best == nil, index == next - 1 { startNext() }
                case .checked(let index, let sample, let health, let end):
                    if let compareUntil, end > compareUntil { break race }
                    pending -= 1
                    tried[index] = sample
                    if let rtt = sample.rtt {
                        if let current = best?.rtt {
                            if rtt < current {
                                best = sample
                                identity = health
                            }
                        } else {
                            best = sample
                            identity = health
                            if pending > 0 {
                                let deadline = end.advanced(by: stagger)
                                compareUntil = deadline
                                group.addTask {
                                    try? await clock.sleep(until: deadline, tolerance: .zero)
                                    return .comparisonEnded
                                }
                            }
                        }
                    } else if best == nil, next < candidates.count, index == next - 1 {
                        startNext()
                    }
                    if pending == 0 { break race }
                case .comparisonEnded:
                    break race
                }
            }
            group.cancelAll()
            let now = Date()
            let attempts = candidates.indices.map { tried[$0] ?? Tried(candidate: candidates[$0], outcome: .unknown, at: now) }
            return (best?.candidate, identity, attempts)
        }
    }

    /// A foreground recheck measures the active address and every alternative in the same round.
    static func measure<C: Clock>(_ candidates: [Candidate], clock: C = ContinuousClock(), check: @escaping Check)
        async -> [Tried] where C.Duration == Duration {
        await withTaskGroup(of: (Int, Tried).self) { group in
            for (index, candidate) in candidates.enumerated() {
                group.addTask {
                    let start = clock.now
                    let outcome = await check(candidate)
                    let rtt = outcome == .answers ? start.duration(to: clock.now) : nil
                    return (index, Tried(candidate: candidate, outcome: outcome, at: Date(), rtt: rtt))
                }
            }
            var tried: [Int: Tried] = [:]
            for await (index, sample) in group { tried[index] = sample }
            return settled(candidates.indices.compactMap { tried[$0] }, among: candidates)
        }
    }

    /// Pairing compares the direct addresses by RTT and keeps relay fallback behind the direct tier.
    static func probePairing(_ candidates: [Candidate], grace: Duration = priorityGrace,
                             inspect: @escaping Inspect = { await healthInspect($0, direct: true) })
        async -> Selection {
        let direct = candidates.filter(\.center)
        let relays = candidates.filter { !$0.center }
        let clock = ContinuousClock()
        if relays.isEmpty {
            let result = await rttRace(direct, clock: clock, inspect: inspect)
            return (Task.isCancelled ? nil : result.winner, result.identity, result.tried)
        }
        if direct.isEmpty {
            return await priorityRace(relays, grace: grace, clock: clock, settle: false, inspect: inspect)
        }
        return await withTaskGroup(of: PairingAnswer.self) { group in
            group.addTask { await .direct(rttRace(direct, clock: clock, inspect: inspect)) }
            group.addTask { await .relay(priorityRace(relays, grace: grace, clock: clock, settle: false, inspect: inspect)) }
            var directResult: Selection?
            var relayResult: Selection?
            for await answer in group {
                switch answer {
                case .direct(let result):
                    directResult = result
                    if result.winner != nil { group.cancelAll() }
                case .relay(let result):
                    relayResult = result
                    if result.winner != nil, directResult == nil, !Task.isCancelled {
                        group.addTask { try? await clock.sleep(for: grace); return .graceOver }
                    }
                case .graceOver:
                    group.cancelAll()
                }
                if let directResult, let relayResult {
                    group.cancelAll()
                    let winner = directResult.winner != nil ? directResult : relayResult
                    return (Task.isCancelled ? nil : winner.winner, winner.identity, directResult.tried + relayResult.tried)
                }
            }
            return (nil, nil, [])
        }
    }

    /// Probes still running when priority selection finishes count as unknown.
    private static func priorityRace<C: Clock>(_ candidates: [Candidate], grace: Duration, clock: C, settle: Bool = true,
                                               inspect: @escaping Inspect)
        async -> Selection where C.Duration == Duration {
        guard !candidates.isEmpty else { return (nil, nil, []) }
        return await withTaskGroup(of: PriorityAnswer.self) { group in
            for (i, c) in candidates.enumerated() {
                group.addTask {
                    let res = await inspect(c)
                    return .done(i, res.outcome, res.identity)
                }
            }
            var pending = Set(candidates.indices)
            var best: (candidate: Candidate, identity: HealthIdentity?)?
            var got: [Int: (HubOutcome, Date)] = [:]
            func decided() -> (winner: Candidate?, identity: HealthIdentity?, tried: [Tried]) {
                let now = Date()
                let tried = candidates.indices.map { i in
                    Tried(candidate: candidates[i], outcome: got[i]?.0 ?? .unknown, at: got[i]?.1 ?? now)
                }
                return (best?.candidate, best?.identity, settle ? settled(tried, among: candidates) : tried)
            }
            for await answer in group {
                switch answer {
                case .done(let i, let outcome, let identity):
                    pending.remove(i)
                    got[i] = (outcome, Date())
                    if outcome == .answers {
                        if best == nil { group.addTask { try? await clock.sleep(for: grace); return .graceOver } }
                        if best.map({ candidates[i].rank < $0.candidate.rank }) ?? true { best = (candidates[i], identity) }
                    }
                case .graceOver:
                    group.cancelAll()
                    return decided()
                }
                if let best, !pending.contains(where: { candidates[$0].rank < best.candidate.rank }) {
                    group.cancelAll()
                    return decided()
                }
            }
            return decided()
        }
    }

    /// Another hub answering a private address (a LAN IPv4 address, ULA, link-local, `.local`) says only that this
    /// network has another device there, not that someone else answers for the hub: couldn't connect, unless every
    /// address the attempt tries (`among`) is private, when nothing else could say more (as Android's
    /// `HubRouteSelector.worst`).
    static func settled(_ tried: [Tried], among candidates: [Candidate]) -> [Tried] {
        let onlyPrivate = candidates.allSatisfy { HubAddressScope.isPrivate($0.url) }
        return tried.map { t in
            guard t.outcome == .notYourHub, !onlyPrivate, HubAddressScope.isPrivate(t.candidate.url) else { return t }
            var t = t
            t.outcome = .unreachable
            return t
        }
    }

    /// The same address however the candidates list writes it (their own dedupe key): its URL without a trailing `/`.
    static func key(_ url: URL) -> String {
        url.absoluteString.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
    }

    /// Pure classification of one `GET /api/v1/health` HTTP response against an optional expected `hub_id` (and
    /// optionally `center.hub_id` on a member hub when `allowCenter` is true, #19592).
    static func healthOutcome(status: Int, data: Data, expectedHubID: String?, allowCenter: Bool = false)
        -> (outcome: HubOutcome, identity: HealthIdentity?) {
        guard status == 200,
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return (.unreachable, nil) }
        func nonEmpty(_ raw: Any?) -> String? {
            guard let s = (raw as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !s.isEmpty else { return nil }
            return s
        }
        let gotHubID = nonEmpty(obj["hub_id"])
        let gotHubName = nonEmpty(obj["hub_name"])
        let gotCenterHubID = nonEmpty((obj["center"] as? [String: Any])?["hub_id"])
        let identity = HealthIdentity(hubID: gotHubID, hubName: gotHubName, centerHubID: gotCenterHubID)
        if let want = nonEmpty(expectedHubID) {
            let matchesHub = gotHubID == want
            let matchesCenter = allowCenter && gotCenterHubID == want
            if !matchesHub && !matchesCenter {
                if gotHubID != nil || (allowCenter && gotCenterHubID != nil) { return (.notYourHub, identity) }
                return (.unreachable, identity)
            }
        }
        return (obj["ok"] as? Bool == true ? .answers : .unreachable, identity)
    }

    /// Runs `GET /api/v1/health` for `candidate`, returning both its `HubOutcome` and parsed `HealthIdentity`.
    static func healthInspect(_ candidate: Candidate, direct: Bool = true, session: URLSession = .shared)
        async -> (outcome: HubOutcome, identity: HealthIdentity?) {
        let config = candidate.config
        var req = URLRequest(url: APIClient(config: config).url("/api/v1/health", direct: direct),
                             cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: 3)
        req.httpMethod = "GET"
        RequestClientMetadata.current.apply(to: &req)
        CloudflareAccess.apply(config.access, to: &req, hub: config.url) // Access in front would answer with its login
        let data: Data, resp: URLResponse
        do {
            (data, resp) = try await config.session(for: req, otherwise: session).data(for: req, delegate: HubOriginRedirects.strict)
        } catch {
            // URLSession reports a rejected trust challenge as cancelled, independently of probe cancellation.
            if config.spkiPin != nil, CloudflareAccess.sameOrigin(req.url, config.url),
               !Task.isCancelled, (error as? URLError)?.code == .cancelled {
                return (.untrusted, nil)
            }
            return (HubOutcome(failure: error), nil)
        }
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 0
        return healthOutcome(status: status, data: data, expectedHubID: candidate.hubID, allowCenter: candidate.allowCenter)
    }

    /// Ensures the paired center (`center: true`) and the member address used to reach it are present in `PairedHub.mesh`
    /// so cold start and routing reuse the existing mesh candidate storage without adding a separate store (#19592).
    static func meshWithMember(_ mesh: [MeshHub]?, centerID: String, centerName: String?,
                               memberID: String?, memberName: String?, memberURL: URL,
                               memberTLSPort: Int? = nil, memberFP: String? = nil, memberFPNext: String? = nil) -> [MeshHub] {
        var out = mesh ?? []
        if let ci = out.firstIndex(where: { $0.hubID == centerID }) {
            if out[ci].center != true { out[ci].center = true }
            if out[ci].name == nil, let centerName, !centerName.isEmpty { out[ci].name = centerName }
        } else {
            out.append(MeshHub(hubID: centerID, name: centerName, online: true, center: true))
        }
        let targetKey = key(memberURL)
        let memberURLString = memberURL.absoluteString
        if let existing = out.firstIndex(where: { m in
            m.hubID != centerID && m.endpoints?.contains { URL(string: $0).map(key) == targetKey } == true
        }) {
            if out[existing].online == false { out[existing].online = true }
            if out[existing].tlsPort == nil { out[existing].tlsPort = memberTLSPort }
            let hadFP = out[existing].fp
            if hadFP == nil { out[existing].fp = memberFP }
            if out[existing].fpNext == nil, hadFP == nil || hadFP == memberFP { out[existing].fpNext = memberFPNext }
            return out
        }
        let cleanMemberID = memberID?.trimmingCharacters(in: .whitespacesAndNewlines)
        let usableMemberID = cleanMemberID.flatMap { !$0.isEmpty && $0 != centerID ? $0 : nil }
        if let mid = usableMemberID, let mi = out.firstIndex(where: { $0.hubID == mid }) {
            var endpoints = out[mi].endpoints ?? []
            endpoints.append(memberURLString)
            out[mi].endpoints = endpoints
            if out[mi].online == false { out[mi].online = true }
            if out[mi].name == nil, let memberName, !memberName.isEmpty { out[mi].name = memberName }
            if out[mi].tlsPort == nil { out[mi].tlsPort = memberTLSPort }
            let hadFP = out[mi].fp
            if hadFP == nil { out[mi].fp = memberFP }
            if out[mi].fpNext == nil, hadFP == nil || hadFP == memberFP { out[mi].fpNext = memberFPNext }
            return out
        }
        out.append(MeshHub(hubID: usableMemberID ?? ("via-" + targetKey), name: memberName, online: true,
                           endpoints: [memberURLString], center: false,
                           tlsPort: memberTLSPort, fp: memberFP, fpNext: memberFPNext))
        return out
    }

    /// Whether the hub answers at its own address (never through its SSH tunnel: this is how the app finds out it
    /// does not need it). An added address must answer as the paired hub (docs/operations/network.md "Client-added
    /// candidates"); the answer is only evidence the address reaches it, never a source of trust.
    static let healthProbe: Probe = { await healthCheck($0) == .answers }

    /// `healthProbe` with why it failed (#11390): passes (`answers`) exactly when `healthProbe` does.
    static let healthCheck: Check = { await healthInspect($0, direct: true).outcome }
}

/// The paired hubs, kept in the keychain. The old single pairing (`Keychain.legacyServerAccount`, the device id in
/// UserDefaults, the watch's credential) moves into the default group the first time it is read.
///
/// Losing the pairing is the thing to avoid: a read that fails (the keychain before the first unlock after boot) is
/// "unknown", not "none", and nothing is written over an unknown registry (`Loaded.unreadable`; AppModel keeps it from
/// saving); the old items are dropped only once the registry is written and reads back the same.
nonisolated enum HubStore {
    private static let account = "hubs"
    static let legacyDeviceIDKey = "auth.deviceID"

    /// What reading the registry came to.
    enum Loaded: Equatable, Sendable {
        /// Read (an empty registry: nothing paired, for sure).
        case registry(HubRegistry)
        /// The keychain could not be read, or held something this build cannot decode: unknown, not unpaired.
        case unreadable
    }

    static func read(_ kc: KeychainAccess = .system, defaults: UserDefaults = .standard) -> Loaded {
        switch kc.read(account) {
        case .found(let data):
            guard let r = try? JSONDecoder().decode(HubRegistry.self, from: data) else { return .unreadable }
            return .registry(r)
        case .failed:
            return .unreadable
        case .missing:
            return migrated(kc, defaults: defaults)
        }
    }

    /// For callers that only read (intents, notification and Live Activity buttons, push registration): unknown
    /// reads as nothing paired. Never save what this returns.
    static func load(_ kc: KeychainAccess = .system) -> HubRegistry {
        if case .registry(let r) = read(kc) { return r }
        return HubRegistry()
    }

    /// Writes the registry and checks it reads back; true when it is there. An empty one deletes the item (and the
    /// old single pairing with it, so it does not come back as a migration): only for a registry known to be empty
    /// (unpairing), never for one that could not be read. Once a registry is there, the old items go too.
    @discardableResult
    static func save(_ registry: HubRegistry, _ kc: KeychainAccess = .system, defaults: UserDefaults = .standard) -> Bool {
        if registry.hubs.isEmpty {
            kc.delete(account)
            dropLegacy(kc, defaults: defaults)
            return true
        }
        guard let data = try? JSONEncoder().encode(registry), kc.write(data, account),
              case .found(let back) = kc.read(account), back == data else { return false }
        dropLegacy(kc, defaults: defaults)
        return true
    }

    /// What the app saves through: nothing at all while the registry it would replace could not be read (`known`
    /// false) — not even an empty one's delete.
    @discardableResult
    static func save(_ registry: HubRegistry, known: Bool, _ kc: KeychainAccess = .system, defaults: UserDefaults = .standard) -> Bool {
        guard known else { return false }
        return save(registry, kc, defaults: defaults)
    }

    /// The old pairing as the default group's only hub. Its old items are dropped only once the registry is written
    /// and reads back; otherwise they stay, the registry is returned from memory, and the next launch moves them again.
    private static func migrated(_ kc: KeychainAccess, defaults: UserDefaults) -> Loaded {
        let legacy: ServerConfig
        switch kc.read(Keychain.legacyServerAccount) {
        case .missing: return .registry(HubRegistry())
        case .failed: return .unreadable
        case .found(let data):
            guard let c = try? JSONDecoder().decode(ServerConfig.self, from: data) else { return .registry(HubRegistry()) }
            legacy = c
        }
        var watch: ServerConfig?
        switch kc.read(Keychain.legacyWatchAccount) {
        case .found(let data): watch = try? JSONDecoder().decode(ServerConfig.self, from: data)
        case .missing: watch = nil
        case .failed: return .unreadable // not now: the watch's credential would be lost
        }
        let hub = PairedHub(config: legacy, group: "", deviceID: defaults.string(forKey: legacyDeviceIDKey), watch: watch,
                            addedAt: .distantPast)
        let r = HubRegistry(hubs: [hub])
        save(r, kc, defaults: defaults) // drops the old items only when it stuck
        return .registry(r)
    }

    private static func dropLegacy(_ kc: KeychainAccess, defaults: UserDefaults) {
        kc.delete(Keychain.legacyServerAccount)
        kc.delete(Keychain.legacyWatchAccount)
        defaults.removeObject(forKey: legacyDeviceIDKey)
    }

    /// The credential to use for a group outside the app's connection (intents, notification buttons): its first hub's.
    static func config(group: String) -> ServerConfig? { load().primary(group)?.config }

    /// The group a push came from: the hub that sent it (`hub_id`), else nil.
    static func group(hubID: String?) -> String? {
        guard let hubID, !hubID.isEmpty else { return nil }
        return load().group(hubID: hubID)
    }

    static var isPaired: Bool { !load().hubs.isEmpty }

    /// A client for a group outside the app's connection (a notification button, the Live Activity's): its first hub
    /// (credentials work on every hub of a group); the first group when it is not known or gone.
    static func client(group: String?) throws -> APIClient {
        let registry = load()
        guard let g = group.flatMap({ registry.primary($0) != nil ? $0 : nil }) ?? registry.groups.first,
              let config = registry.primary(g)?.config else { throw NotPaired() }
        var client = APIClient(config: config, group: g)
        TaskRouteCapabilities.apply(TaskRouteCapabilities.remembered(g), to: &client)
        return client
    }

    /// No hub paired (what a notification or Live Activity button says when it has nothing to talk to).
    struct NotPaired: LocalizedError, Sendable {
        var errorDescription: String? { String(localized: "Not paired yet. Open Persona and connect to a hub first.") }
    }
}
