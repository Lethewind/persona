import Foundation
import PersonaWire

/// Pairs this Mac from a `persona://pair` link: trades the temporary token for this device's own `full` credential
/// (`POST /api/v1/auth/tokens`, kind `web` like the desktop shell's browser session) at the first candidate that answers,
/// then keeps the account. A second link for the same hub replaces the earlier credential (`replaces`).
public final class Pairing {
    public typealias TransportFactory = (SPKIPinSet?) -> HubTransporting

    private let store: HubAccountStore
    private let makeTransport: (URL, SPKIPinSet?) -> HubTransporting
    private let deviceName: String

    public init(store: HubAccountStore, deviceName: String = Host.current().localizedName ?? "Mac") {
        self.store = store
        self.deviceName = deviceName
        self.makeTransport = { URLSessionTransport(pinSet: $1, pinnedOrigin: $0) }
    }

    public init(store: HubAccountStore, deviceName: String = Host.current().localizedName ?? "Mac",
                makeTransport: @escaping TransportFactory) {
        self.store = store
        self.deviceName = deviceName
        self.makeTransport = { _, pinSet in makeTransport(pinSet) }
    }

    public func pair(_ link: PairLink) async throws -> HubAccount {
        var lastError: Error = HubError.unreachable("no candidate")
        let previous = store.load()
        for base in link.candidates {
            let candidatePins = link.pinSet(for: base)
            let client = HubClient(base: base, token: link.token, transport: makeTransport(base, candidatePins))
            var body: [String: Any] = ["name": deviceName, "kind": "web"]
            if let previous, previous.hubID != nil, previous.hubID == link.hubID, let old = previous.credentialID {
                body["replaces"] = old
            }
            do {
                let data = try await client.post("/api/v1/auth/tokens", json: body)
                guard let object = try JSONSerialization.jsonObject(with: data) as? [String: Any],
                      let token = object["token"] as? String, !token.isEmpty else { throw HubError.badResponse }
                let account = HubAccount(url: base, hubID: link.hubID,
                                         pin: candidatePins.map { HubPin($0.primary) },
                                         pinNext: candidatePins?.next.map(HubPin.init),
                                         token: token, credentialID: object["id"] as? String, deviceName: deviceName)
                store.save(account)
                return account
            } catch let error as HubError {
                switch error {
                case .unreachable, .pinMismatch:
                    lastError = error
                    continue
                default:
                    throw error
                }
            }
        }
        throw lastError
    }

    /// Forgets the hub on this Mac and, when the hub answers, revokes this device's credential there.
    public func signOut() async {
        guard let account = store.load() else { return }
        if let id = account.credentialID {
            let client = HubClient(base: account.url, token: account.token, transport: makeTransport(account.url, account.pinSet))
            _ = try? await client.call(.delete, "/api/v1/auth/tokens/\(id.addingPercentEncoding(withAllowedCharacters: .alphanumerics) ?? id)")
        }
        store.clear()
    }
}
