import Foundation
import PersonaWire

/// The paired hub as this Mac keeps it: where it is, its pin and this device's own credential (the `jd_` token from
/// `POST /api/v1/auth/tokens`, never the pairing link's temporary one). Kept in the keychain through PersonaWire's
/// `Keychain`, as the iOS app keeps its pairing.
public struct HubAccount: Codable, Equatable, Sendable {
    public var url: URL
    public var hubID: String?
    public var pin: HubPin?
    public var pinNext: HubPin?
    public var token: String
    public var credentialID: String?
    public var deviceName: String

    public var pinSet: SPKIPinSet? {
        pin.map { SPKIPinSet(primary: $0.spki, next: pinNext?.spki) }
    }

    public init(url: URL, hubID: String? = nil, pin: HubPin? = nil, pinNext: HubPin? = nil, token: String,
                credentialID: String? = nil, deviceName: String) {
        self.url = url
        self.hubID = hubID
        self.pin = pin
        self.pinNext = (pin != nil && pinNext != pin) ? pinNext : nil
        self.token = token
        self.credentialID = credentialID
        self.deviceName = deviceName
    }

    /// The web client's address for the same route, for features the Mac app hands to the browser. A hub served under
    /// a sub-path (`https://host/<prefix>`, behind a reverse proxy) keeps its prefix; the route's own escapes and query
    /// stay as written.
    public func webURL(route: String) -> URL? {
        guard var comps = URLComponents(url: url, resolvingAgainstBaseURL: false) else { return nil }
        let full = route.hasPrefix("/") ? route : "/" + route
        let parts = full.split(separator: "?", maxSplits: 1, omittingEmptySubsequences: false).map(String.init)
        var prefix = comps.percentEncodedPath
        while prefix.hasSuffix("/") { prefix.removeLast() }
        guard let path = URLComponents(string: parts[0])?.percentEncodedPath else { return nil }
        comps.percentEncodedPath = prefix + path
        comps.percentEncodedQuery = parts.count > 1 ? URLComponents(string: "?" + parts[1])?.percentEncodedQuery : nil
        comps.fragment = nil
        return comps.url
    }
}

/// Where the account lives. The protocol keeps tests off the real keychain.
public protocol HubAccountStore: AnyObject {
    func load() -> HubAccount?
    @discardableResult func save(_ account: HubAccount) -> Bool
    func clear()
}

public final class KeychainHubAccountStore: HubAccountStore {
    public static let account = "mac.hub.account"

    public init() {}

    public func load() -> HubAccount? {
        Keychain.load(account: Self.account).flatMap { try? JSONDecoder().decode(HubAccount.self, from: $0) }
    }

    @discardableResult
    public func save(_ account: HubAccount) -> Bool {
        guard let data = try? JSONEncoder().encode(account) else { return false }
        return Keychain.save(data, account: Self.account, thisDeviceOnly: true)
    }

    public func clear() { Keychain.delete(account: Self.account) }
}

public final class MemoryHubAccountStore: HubAccountStore {
    public var account: HubAccount?

    public init(_ account: HubAccount? = nil) { self.account = account }

    public func load() -> HubAccount? { account }

    @discardableResult
    public func save(_ account: HubAccount) -> Bool {
        self.account = account
        return true
    }

    public func clear() { account = nil }
}
