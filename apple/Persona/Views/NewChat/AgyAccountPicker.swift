import PersonaModuleAPI
import PersonaWire
import SwiftUI

nonisolated struct AgyAccountChoice: Hashable, Sendable {
    let machine: MachineRef
    let launcher: String

    static func matches(_ name: String) -> Bool {
        name == "agy" || (name.hasPrefix("agy@") && name.count > 4)
    }

    static func products(_ launchers: [Launcher]) -> [Launcher] {
        var included = false
        return launchers.filter { launcher in
            guard matches(launcher.name) else { return true }
            defer { included = true }
            return !included
        }
    }

    func selected(on target: MachineRef, in launchers: [Launcher]) -> Launcher? {
        guard machine == target, Self.matches(launcher) else { return nil }
        return launchers.first { $0.name == launcher }
    }

    static func requiresPick(on machine: MachineRef, changedComputer: Bool, launcher: String, resolved: String,
                             choice: Self?, exhausted: Self?, accounts: AgyAccounts?) -> Bool {
        guard exhausted != nil || (changedComputer && (matches(launcher) || matches(resolved))) else { return false }
        guard launcher == resolved, choice == Self(machine: machine, launcher: launcher), let accounts else { return true }
        return !accounts.canSelect(launcher, excluding: exhausted?.machine == machine ? exhausted?.launcher : nil)
    }
}

nonisolated struct AgyAccounts: Sendable {
    nonisolated struct Account: Identifiable, Sendable {
        let id: String
        let launcher: Launcher?
        let profile: AgyProfileView?
        let identity: String
        var related: [String] = []

        var title: String {
            if id == "agy" { return String(localized: "Default account") }
            let name = profile?.displayName ?? launcher?.displayName
            guard let name, !name.isEmpty, name != id else { return id }
            return "\(name) · \(id)"
        }

        var signedIn: Bool? {
            launcher?.health?.state == "not_logged_in" ? false : profile?.signedIn
        }

        var selectable: Bool {
            launcher != nil && launcher?.block == nil && signedIn != false && profile?.enabled != false
        }

        var usage: String {
            func reading(_ percent: Double?) -> String {
                percent.map { "\($0.formatted())%" } ?? StateName.unknown.text
            }
            return "Gemini \(reading(profile?.gemini5h)) · Claude/GPT \(reading(profile?.claudeGPT5h))"
        }
    }

    let rows: [Account]
    let availableCount: Int

    init(launchers: [Launcher], profiles: [AgyProfileView]) {
        // Accounts keep the profile order, then launchers that have no profile; a repeated name
        // keeps its first position and its last launcher or profile.
        let profileRows = profiles.compactMap { profile -> (name: String, profile: AgyProfileView)? in
            guard let name = profile.launcher, AgyAccountChoice.matches(name) else { return nil }
            return (name, profile)
        }
        let details = Dictionary(profileRows.map { ($0.name, $0.profile) }) { _, latest in latest }
        let matchedLaunchers = launchers.filter { AgyAccountChoice.matches($0.name) }
        let byName = Dictionary(matchedLaunchers.map { ($0.name, $0) }) { _, latest in latest }
        let names = (profileRows.map { $0.name } + matchedLaunchers.map(\.name).filter { details[$0] == nil })
            .reduce(into: [String]()) { unique, name in
                if !unique.contains(name) { unique.append(name) }
            }
        let accounts = names.map { name in
            let profile = details[name]
            let owner = profile?.duplicateOf.flatMap { $0.isEmpty ? nil : $0 } ?? name
            return Account(id: name, launcher: byName[name], profile: profile, identity: owner)
        }
        let groups = Dictionary(grouping: accounts, by: \.identity)
        rows = accounts.map { row in
            var account = row
            var names = groups[row.identity]?.map(\.id) ?? []
            if !names.contains(row.identity) { names.insert(row.identity, at: 0) }
            account.related = names.filter { $0 != row.id }
            return account
        }
        availableCount = Set(accounts.filter {
            $0.selectable && $0.signedIn == true && $0.profile?.enabled == true
        }.map(\.identity)).count
    }

    func identity(of name: String?) -> String? {
        rows.first { $0.id == name }?.identity ?? name
    }

    func canSelect(_ name: String, excluding: String?) -> Bool {
        guard let account = rows.first(where: { $0.id == name }) else { return false }
        return account.selectable && account.identity != identity(of: excluding)
    }
}

struct AgyProductRow: View {
    @Environment(AppModel.self) private var app
    let profiles: AgyProfilesModel
    let selected: String?

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            Text("Antigravity").font(Theme.Font.heading).foregroundStyle(.primary)
            if profiles.online(app), let count = profiles.availableCount, count > 1 {
                Text("· \(count) accounts").font(Theme.Font.secondary).foregroundStyle(.secondary)
            }
            Spacer(minLength: Theme.Space.s)
            if let selected, AgyAccountChoice.matches(selected) {
                ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent)
            }
            ThemedIcon(Theme.Icon.disclosure).foregroundStyle(.secondary)
        }
        .lineLimit(1)
        .contentShape(.rect)
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(AgyAccountChoice.matches(selected ?? "") ? .isSelected : [])
    }
}

struct AgyAccountRow: View {
    let account: AgyAccounts.Account

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(account.title).font(Theme.Font.heading).foregroundStyle(.primary)
            HStack(spacing: Theme.Space.s) {
                if account.profile?.enabled == false { Text("Disabled") }
                if let signedIn = account.signedIn {
                    Text(signedIn ? String(localized: "Signed in") : String(localized: "Not signed in"))
                } else {
                    Text("Sign-in unknown")
                }
                if let active = account.profile?.activeSessions ?? account.launcher?.activeSessions {
                    Text("Active sessions: \(active)")
                }
            }
            Text("5h used · \(account.usage)").monospacedDigit()
            if let block = account.launcher?.block { LauncherBlockLine(block: block) }
            if !account.related.isEmpty {
                Text("Same sign-in as \(account.related.joined(separator: ", ")). Shares the same quota.")
                    .foregroundStyle(Theme.cautionText)
            }
        }
        .font(Theme.Font.label)
        .foregroundStyle(.secondary)
        .accessibilityElement(children: .combine)
    }
}

struct AgyAccountPicker: View {
    @Environment(AppModel.self) private var app
    let profiles: AgyProfilesModel
    let selected: String?
    var excluding: String? = nil
    var pick: (AgyAccountChoice) -> Void
    @State private var managing = false

    private var showsManageAccounts: Bool {
        app.link(profiles.machine.group)?.agyAccountsShellPlacements.showsAgyManageAccounts ?? true
    }

    var body: some View {
        let accounts = profiles.accounts
        let online = profiles.online(app)
        let excludedIdentity = accounts.identity(of: excluding)
        List {
            Section(app.machine(profiles.machine)?.title ?? profiles.machine.id) {
                AgyProfilesStatus(profiles: profiles)
                ForEach(accounts.rows) { account in
                    let current = selected == account.id
                    Button {
                        Haptics.tap()
                        pick(AgyAccountChoice(machine: profiles.machine, launcher: account.id))
                    } label: {
                        HStack {
                            AgyAccountRow(account: account)
                            Spacer(minLength: Theme.Space.s)
                            if current { ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent) }
                        }
                        .contentShape(.rect)
                    }
                    .disabled(!online || !account.selectable || account.identity == excludedIdentity
                              || (profiles.loading && profiles.list == nil))
                    .accessibilityAddTraits(current ? .isSelected : [])
                    .accessibilityIdentifier("agy.account.\(account.id)")
                }
            }
            if showsManageAccounts {
                Button("Manage Antigravity accounts") { managing = true }
                    .lineLimit(1)
            }
        }
        .navigationTitle("Choose an account")
        .themedPage()
        .refreshable { await profiles.load(app) }
        .task(id: online) { await profiles.load(app) }
        .sheet(isPresented: $managing) {
            AgyProfilesSheet(profiles: profiles)
        }
    }
}
