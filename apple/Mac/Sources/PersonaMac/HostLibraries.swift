import PersonaWire
import AppKit
import Foundation
import LoomCore
import PersonaMacKit
import PersonaMacLoom

/// Implements the profile's `hub` and `app` libraries for one Loom view. `hub.*` only reaches `/api/v1/` paths on the
/// paired hub (HubClient refuses anything else); `app.*` only opens in-app routes, hub web pages, or http(s) links.
@MainActor
final class HostLibraries {
    weak var controller: AppController?

    init(controller: AppController) {
        self.controller = controller
    }

    func make() -> LoomLibraries {
        guard let controller else { return LoomLibraries.standard }
        let libs = controller.profile.libraries()
        for (name, method) in [("hub.get", HubMethod.get), ("hub.delete", .delete), ("hub.post", .post), ("hub.put", .put), ("hub.patch", .patch)] {
            libs.implementAsync(name) { [weak self] args, call in
                self?.hub(method, args, call)
            }
        }
        // a new id on every call: the hub and node treat a repeated client_msg_id as a retry of the same send
        libs.implement("hub.clientID") { _ in .string(HubClient.newClientID()) }
        libs.implement("hub.followUpSteer") { [weak controller] args in
            guard let controller, args.count == 4, let machine = args[0].asString, let session = args[1].asString,
                  let text = args[2].asString else { return .null }
            return controller.sidebarAssistant?.followUpSteer(machine: machine, session: session, text: text,
                                                              sessions: controller.sessions, cardWaits: args[3] == .bool(true)) ?? .null
        }
        libs.implement("hub.query") { args in .string(HubClient.queryValue(args.first?.asString ?? "")) }
        libs.implementAction("hub.watch") { [weak self] args, _ in
            self?.controller?.watchSession(machineID: args.first?.asString ?? "", sessionID: args.count > 1 ? args[1].asString ?? "" : "")
        }
        libs.implementAction("app.open") { [weak self] args, _ in
            if let path = args.first?.asString { self?.controller?.open(path: path) }
        }
        libs.implementAction("app.openWeb") { [weak self] args, _ in
            if let path = args.first?.asString { self?.controller?.openWeb(path: path) }
        }
        libs.implementAction("app.openTerminalMenu") { [weak self] args, _ in
            if let path = args.first?.asString { self?.controller?.window.openTerminalMenu(path: path) }
        }
        libs.implementAction("app.openURL") { args, _ in
            guard let raw = args.first?.asString, let url = URL(string: raw),
                  let scheme = url.scheme?.lowercased(), scheme == "https" || scheme == "http" else { return }
            NSWorkspace.shared.open(url)
        }
        libs.implementAction("app.copy") { args, _ in
            NSPasteboard.general.clearContents()
            NSPasteboard.general.setString(args.first?.asString ?? "", forType: .string)
        }
        libs.implementAsync("app.pair") { [weak self] args, call in
            guard let controller = self?.controller else { return call.fail(.string("unreachable")) }
            Task { @MainActor in
                switch await controller.pair(args.first?.asString ?? "") {
                case let .success(hub): call.reply(.string(hub))
                case let .failure(failure): call.fail(.string(failure.code))
                }
            }
        }
        libs.implementAsync("app.signOut") { [weak self] _, call in
            guard let controller = self?.controller else { return call.reply(.bool(true)) }
            Task { @MainActor in
                await controller.signOut()
                call.reply(.bool(true))
            }
        }
        libs.implementAsync("app.settings") { [weak self] _, call in
            guard let controller = self?.controller else { return call.fail(.string("unreachable")) }
            call.reply(controller.settingsValue())
        }
        libs.implementAsync("app.setSetting") { [weak self] args, call in
            guard let controller = self?.controller, let name = args.first?.asString else { return call.fail(.string("http")) }
            do {
                try controller.settings.set(name, args.count > 1 ? args[1] : .bool(false))
                call.reply(controller.settingsValue())
            } catch {
                call.fail(.string("http"))
            }
        }
        libs.implementAsync("app.editTerminalPlacement") { [weak self] args, call in
            guard let controller = self?.controller, let choice = args.first?.asString else { return call.fail(.string("http")) }
            Task { @MainActor in
                await controller.editTerminalPlacement(choice)
                call.reply(.null)
            }
        }
        libs.implementAsync("app.editSecondaryPlacement") { [weak self] args, call in
            guard let controller = self?.controller, args.count == 3,
                  let region = args[0].asString, let id = args[1].asString, let choice = args[2].asString else {
                return call.fail(.string("http"))
            }
            Task { @MainActor in
                await controller.editSecondaryPlacement(region: region, id: id, choice: choice)
                call.reply(.null)
            }
        }
        libs.implementAction("app.openRecommendationReview") { [weak self] _, _ in
            self?.controller?.openRecommendationReview()
        }
        libs.implementAction("app.closeRecommendationReview") { [weak self] _, _ in
            self?.controller?.closeRecommendationReview()
        }
        libs.implementAction("app.approveRecommendationChange") { [weak self] args, _ in
            guard let id = args.first?.asString else { return }
            self?.controller?.approveRecommendationChange(id)
        }
        libs.implementAction("app.cancelRecommendationChange") { [weak self] args, _ in
            guard let id = args.first?.asString else { return }
            self?.controller?.cancelRecommendationChange(id)
        }
        libs.implementAction("app.ignoreRecommendation") { [weak self] _, _ in
            self?.controller?.ignoreRecommendation()
        }
        libs.implementAsync("app.applyRecommendationSelection") { [weak self] _, call in
            guard let controller = self?.controller else { return call.reply(.bool(false)) }
            Task { @MainActor in
                call.reply(.bool(await controller.applyRecommendationSelection()))
            }
        }
        libs.implementAsync("app.undoProtectedChange") { [weak self] _, call in
            guard let controller = self?.controller else { return call.reply(.null) }
            Task { @MainActor in
                await controller.undoProtectedChange()
                call.reply(.null)
            }
        }
        libs.implementAction("app.selectPromptConversation") { [weak self] args, _ in
            guard let self, let controller = self.controller, args.count == 3,
                  let machine = args[0].asString, let session = args[1].asString else { return }
            let manager = args[2].asString.flatMap { $0.isEmpty ? nil : $0 }
            controller.window.selectPromptConversation(machine: machine, session: session, manager: manager, from: self)
        }
        libs.implement("app.savedPromptDraft") { [weak self] args in
            guard let self, let choice = args.first else { return .null }
            return self.controller?.window.savedPromptDraft(choice, from: self) ?? .null
        }
        libs.implementAsync("app.editSavedPromptPlacement") { [weak self] args, call in
            guard let controller = self?.controller, args.count == 3,
                  let id = args[0].asString, let choice = args[1].asString, let generation = args[2].asInt else {
                return call.fail(.string("http"))
            }
            Task { @MainActor in
                if generation == controller.savedPrompts.generation {
                    switch choice {
                    case "retry": controller.savedPrompts.retry()
                    case "restoreAll": await controller.savedPrompts.placements.restoreDefaults(in: SavedPromptPlacement.region.id)
                    default: await controller.savedPrompts.edit(id, choice: choice, generation: generation)
                    }
                }
                call.reply(.null)
            }
        }
        libs.implementAsync("app.dictationPermissions") { _, call in
            call.reply(DictationController.permissions())
        }
        libs.implementAsync("app.requestDictationPermission") { args, call in
            let kind = args.first?.asString ?? ""
            Task { @MainActor in
                await DictationController.request(kind)
                call.reply(DictationController.permissions())
            }
        }
        return libs
    }

    private func hub(_ method: HubMethod, _ args: [Value], _ call: LoomCall) {
        guard let controller, let client = controller.client else { return call.fail(.string("unauthorized")) }
        guard let path = args.first?.asString else { return call.fail(.string("bad_path")) }
        var body: Data?
        let managerIndex: Int
        switch method {
        case .get, .delete:
            managerIndex = 1
        case .post, .put, .patch:
            if args.count > 1, args[1] != .null {
                body = try? JSONSerialization.data(withJSONObject: ValueJSON.object(args[1]), options: [.fragmentsAllowed])
            }
            managerIndex = 2
        }
        let manager = args.count > managerIndex ? args[managerIndex].asString.flatMap { $0.isEmpty ? nil : $0 } : nil
        Task { @MainActor in
            do {
                let data = try await client.call(method, path, body: body, manager: manager)
                call.reply(try ValueJSON.value(data: data))
            } catch let error as HubError {
                if case .unauthorized = error { controller.hubSaidUnauthorized() }
                call.fail(.string(controller.profile.errorCode(error.code)))
            } catch {
                call.fail(.string("bad_response"))
            }
        }
    }
}
