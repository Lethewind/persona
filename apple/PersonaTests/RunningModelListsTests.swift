import BeautifulUI
import Foundation
import SwiftUI
import Testing
@testable import Persona
import PersonaWire

/// A running Claude Code session's model menus offer the launcher's list (#3754), New Agent's rows for that launcher,
/// instead of the fixed Default / Opus / Sonnet / Haiku: Fable and the versions a gateway serves too.
@MainActor @Suite struct RunningModelListsTests {
    private let list = [
        AgentModel(id: "default", name: "Default (recommended)", resolved: "claude-opus-5-5", isDefault: true),
        AgentModel(id: "opus", name: "Opus", resolved: "claude-opus-5-5"),
        AgentModel(id: "claude-fable-5-1", name: "Fable 5.1", resolved: "claude-fable-5-1"),
        AgentModel(id: "claude-fable-5-2", name: "Fable 5.2", resolved: "claude-fable-5-2"),
        AgentModel(id: "claude-opus-4-8", name: "Opus 4.8"),
        AgentModel(id: "claude-sonnet-5-5", name: "Sonnet 5.5", aliases: ["sonnet", "fable"]),
        AgentModel(id: "vendor/typed", name: "vendor/typed", custom: true),
    ]

    private func session(_ extra: String = "") throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"s1","status":"idle","state":"idle","pane_id":"p1"\#(extra)}"#.utf8))
    }

    @Test func theMenuIsTheList() {
        #expect(PromptItems.runningModels(nil, list: list).map(\.id) == list.map(\.id))
        let names = Dictionary(uniqueKeysWithValues: PromptItems.runningModels(nil, list: list).map { ($0.id, $0.name) })
        #expect(names["claude-fable-5-2"] == "Fable 5.2")
        // An alias is named by the version it stands for; Default keeps its label, and typed IDs format via ModelNames
        // while retaining the raw ID in their detail tag.
        #expect(names["opus"] == "Opus 5.5")
        #expect(names["default"] == "Default (recommended)")
        #expect(names["vendor/typed"] == "Typed")
        #expect(PromptItems.runningModels(nil, list: list).first { $0.id == "vendor/typed" }?.tag == "vendor/typed")
        #expect(PromptItems.runningModels(nil, list: list).first { $0.id == "opus" }?.tag == "opus → claude-opus-5-5")
        #expect(PromptItems.composerModels(running: nil, list: list).last?.id == PromptItems.otherModel.id)
        // No list (not read yet, or none): the fixed aliases.
        #expect(PromptItems.runningModels(nil, list: nil).map(\.id) == PromptItems.claudeModels.map(\.id))
        #expect(PromptItems.runningModels(nil, list: []).map(\.id) == PromptItems.claudeModels.map(\.id))
    }

    /// Ticked by its exact ID, else the alias that stands for it (not Default); a version is never folded into its family.
    @Test func theRunningModelIsTickedByItsID() {
        #expect(PromptItems.runningModelID("claude-fable-5-2", list: list) == "claude-fable-5-2")
        #expect(PromptItems.runningModelID("claude-opus-5-5", list: list) == "opus")
        #expect(PromptItems.runningModelID("claude-opus-4-8", list: list) == "claude-opus-4-8")
        #expect(PromptItems.runningModelID("sonnet", list: list) == "claude-sonnet-5-5")
        #expect(PromptItems.runningModelID("FABLE", list: list) == "claude-sonnet-5-5")
        #expect(PromptItems.unlistedModel("sonnet", list: list) == nil, "a folded alias is not a second Current row")
        #expect(PromptItems.runningModelID(nil, list: list) == "default")
        #expect(PromptItems.runningModelID("<synthetic>", list: list) == "default")
        // One the list doesn't have is a row of its own, the one ticked.
        #expect(PromptItems.unlistedModel("claude-sonnet-4-6", list: list) == "claude-sonnet-4-6")
        #expect(PromptItems.runningModels("claude-sonnet-4-6", list: list).last?.id == "claude-sonnet-4-6")
        #expect(PromptItems.unlistedModel("claude-fable-5-1", list: list) == nil)
        #expect(PromptItems.unlistedModel(nil, list: list) == nil)
    }

    @Test func pickingSendsTheVersion() {
        #expect(PromptItems.modelPick("claude-fable-5-1", running: "claude-fable-5-2", list: list) == .send("/model claude-fable-5-1"))
        #expect(PromptItems.modelPick("opus", running: "claude-opus-5-5", list: list) == .keep)
        #expect(SessionModes.modelPatch("claude-opus-4-8", current: "claude-opus-5-5", list: list) == "claude-opus-4-8")
        #expect(SessionModes.modelPatch("opus", current: "claude-opus-5-5", list: list) == nil)
        #expect(PromptItems.modelPick("claude-sonnet-5-5", running: "sonnet", list: list) == .keep)
        #expect(SessionModes.modelPatch("claude-sonnet-5-5", current: "fable", list: list) == nil)
        #expect(SessionModes.modelPatch("default", current: "claude-fable-5-2", list: list) == "default")
    }

    /// Read once per computer and launcher; a launcher that passes its own --model, or no list, keeps the fixed aliases.
    @Test func readsTheSessionsLauncherList() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/machines/box/launchers/claude/models", json: """
            {"agent":"claude","models":[{"id":"default","name":"Default","default":true},{"id":"claude-fable-5-2","name":"Fable 5.2"}]}
            """)
        hub.on("GET", "/api/v1/machines/box/launchers/pinned/models", json: """
            {"agent":"claude","models":[{"id":"opus","name":"Opus"}],"locked":"it passes its own --model"}
            """)
        let lists = RunningModelLists(deps: .init(api: { _ in hub.client }))
        let key = SessionKey(machineID: "box", sessionID: "s1")
        let s = try session()
        #expect(lists.models(key, s) == nil)
        await lists.load(key, s)
        #expect(lists.models(key, s)?.map(\.id) == ["default", "claude-fable-5-2"])
        await lists.load(key, s)
        #expect(hub.sent("GET", "/api/v1/machines/box/launchers/claude/models").count == 1)
        let pinned = try session(#","launcher":"pinned""#)
        await lists.load(key, pinned)
        #expect(lists.models(key, pinned) == nil)
        // A session that can't switch (Codex) has no list.
        #expect(lists.models(key, try session(#","agent":"codex""#)) == nil)
    }

    /// Models that share a display name append their exact model ID so built-in Default entries and custom catalog
    /// models (without `/` or sharing the same route prefix) stay distinct while sending the exact ID (#5575).
    @Test func duplicateDisplayNamesShowExactModelID() {
        let codexCatalog = [
            AgentModel(id: "gpt-5.4", name: "GPT-5.4", isDefault: true),
            AgentModel(id: "custom-gpt-5.4", name: "GPT-5.4"),
            AgentModel(id: "codex-fast", name: "Internal Coder"),
            AgentModel(id: "codex-deep", name: "Internal Coder"),
            AgentModel(id: "team/model-a", name: "Team Pro (team)"),
            AgentModel(id: "team/model-b", name: "Team Pro (team)"),
            AgentModel(id: "gpt-5.4-mini", name: "GPT-5.4 Mini"),
        ]
        let rows = PromptItems.runningModels("custom-gpt-5.4", list: codexCatalog)
        #expect(rows.map(\.id) == codexCatalog.map(\.id))
        let names = Dictionary(uniqueKeysWithValues: rows.map { ($0.id, $0.name) })
        #expect(names["gpt-5.4"] == "GPT-5.4 · gpt-5.4")
        #expect(names["custom-gpt-5.4"] == "GPT-5.4 · custom-gpt-5.4")
        #expect(names["codex-fast"] == "Internal Coder · codex-fast")
        #expect(names["codex-deep"] == "Internal Coder · codex-deep")
        #expect(names["team/model-a"] == "Team Pro (team) · team/model-a")
        #expect(names["team/model-b"] == "Team Pro (team) · team/model-b")
        // Unique display names stay untouched.
        #expect(names["gpt-5.4-mini"] == "GPT-5.4 Mini")
        // Selection matches and dispatches the exact model ID.
        #expect(PromptItems.runningModelID("custom-gpt-5.4", list: codexCatalog) == "custom-gpt-5.4")
        #expect(PromptItems.runningModelID("gpt-5.4", list: codexCatalog) == "gpt-5.4")
        #expect(SessionModes.modelPatch("custom-gpt-5.4", current: "gpt-5.4", list: codexCatalog) == "custom-gpt-5.4")
    }

    /// Collisions also cover raw IDs formatted to the same display name, case-only display name differences, exact-ID
    /// rows without self-duplication, and unlisted running models matching a listed row's name (#5575).
    @Test func duplicateDisplayNamesCoverFormattingCaseAndUnlistedCollisions() {
        let formattedCollision = [
            AgentModel(id: "gpt-5.4", name: "gpt-5.4", isDefault: true),
            AgentModel(id: "vendor/gpt-5.4", name: "vendor/gpt-5.4"),
        ]
        let formattedNames = Dictionary(uniqueKeysWithValues: PromptItems.runningModels(nil, list: formattedCollision).map { ($0.id, $0.name) })
        #expect(formattedNames["gpt-5.4"] == "GPT-5.4 · gpt-5.4")
        #expect(formattedNames["vendor/gpt-5.4"] == "GPT-5.4 · vendor/gpt-5.4")

        let formattedHyphenCollision = [
            AgentModel(id: "custom-x", name: "custom-x"),
            AgentModel(id: "team/custom-x", name: "Custom-X"),
        ]
        let formattedHyphenNames = Dictionary(uniqueKeysWithValues: PromptItems.runningModels(nil, list: formattedHyphenCollision).map { ($0.id, $0.name) })
        #expect(formattedHyphenNames["custom-x"] == "Custom X · custom-x")
        #expect(formattedHyphenNames["team/custom-x"] == "Custom X · team/custom-x")

        let caseAndExact = [
            AgentModel(id: "CustomX", name: "CustomX"),
            AgentModel(id: "team/other-x", name: "customx"),
        ]
        let caseNames = Dictionary(uniqueKeysWithValues: PromptItems.runningModels(nil, list: caseAndExact).map { ($0.id, $0.name) })
        #expect(caseNames["CustomX"] == "CustomX")
        #expect(caseNames["team/other-x"] == "customx · team/other-x")

        let unlistedList = [AgentModel(id: "team/other-y", name: "custom-y")]
        let unlistedRows = PromptItems.runningModels("custom-y", list: unlistedList)
        let unlistedNames = Dictionary(uniqueKeysWithValues: unlistedRows.map { ($0.id, $0.name) })
        #expect(unlistedNames["team/other-y"] == "custom-y · team/other-y")
        #expect(unlistedNames["custom-y"] == "custom-y")
    }

    /// A Codex Desktop session reporting only `space_kind: "codex_app"` (without `agent`, `source_kind`, or `launcher`)
    /// resolves the `codex-app` catalog in `RunningModelLists` instead of requesting Claude's catalog (#51583).
    @Test func spaceOnlyCodexDesktopSessionLoadsCodexAppCatalog() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/machines/box/launchers/codex-app/models", json: """
            {"agent":"codex","models":[{"id":"gpt-5.4","name":"GPT-5.4","default":true},{"id":"custom-gpt-5.4","name":"GPT-5.4"}]}
            """)
        let lists = RunningModelLists(deps: .init(api: { _ in hub.client }))
        let key = SessionKey(machineID: "box", sessionID: "s-codex-space")
        let spaceOnly = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"s-codex-space","status":"working","state":"working","space_kind":"codex_app","capabilities":{"read":true,"send":true,"model":true}}"#.utf8))
        #expect(SessionModes.launcher(spaceOnly) == "codex-app")
        #expect(!SessionModes.offersModels(spaceOnly, list: lists.models(key, spaceOnly)))
        await lists.load(key, spaceOnly)
        #expect(hub.sent("GET", "/api/v1/machines/box/launchers/codex-app/models").count == 1)
        #expect(hub.sent("GET", "/api/v1/machines/box/launchers/claude/models").isEmpty)
        let loaded = lists.models(key, spaceOnly)
        #expect(loaded?.map(\.id) == ["gpt-5.4", "custom-gpt-5.4"])
        #expect(SessionModes.offersModels(spaceOnly, list: loaded))
    }

    /// Long disambiguated model IDs keep the full exact model ID in menu rows while keeping the selected composer
    /// trigger button compact and bounded so trailing mic/send controls are never crowded out (#51583).
    @Test func longDisambiguatedModelIDsKeepMenuFullAndBoundTriggerTitle() {
        let longID = "enterprise-provider/custom-codex-gpt-5.4-high-throughput-2026-04-01"
        let catalog = [
            AgentModel(id: "gpt-5.4", name: "GPT-5.4", isDefault: true),
            AgentModel(id: longID, name: "GPT-5.4"),
            AgentModel(id: "gpt-5.4-mini", name: "GPT-5.4 Mini"),
        ]
        let rows = PromptItems.runningModels(longID, list: catalog)
        let byID = Dictionary(uniqueKeysWithValues: rows.map { ($0.id, $0) })

        // Menu rows retain full disambiguation for both colliding entries.
        #expect(byID["gpt-5.4"]?.name == "GPT-5.4 · gpt-5.4")
        #expect(byID[longID]?.name == "GPT-5.4 · \(longID)")
        // Short disambiguated entry keeps its compact disambiguated trigger; long ID falls back to base display name.
        #expect(PromptBar.modelTriggerTitle(actionTitle: nil, currentModel: byID["gpt-5.4"]) == "GPT-5.4 · gpt-5.4")
        #expect(PromptBar.modelTriggerTitle(actionTitle: nil, currentModel: byID[longID]) == "GPT-5.4")
        // Non-colliding rows keep nil triggerTitle and render their display name directly.
        #expect(byID["gpt-5.4-mini"]?.triggerTitle == nil)
        #expect(PromptBar.modelTriggerTitle(actionTitle: nil, currentModel: byID["gpt-5.4-mini"]) == "GPT-5.4 Mini")
        // PromptBar also caps the trigger width within the composer's remaining space after leading/trailing controls.
        let reserved = PromptComposer.trailingReservedWidth(for: .large)
        let stackedMax = PromptBar.modelButtonMaxWidth(
            containerWidth: 360,
            controlSize: PromptComposer.control,
            wide: true,
            showsMention: true,
            showsCommand: true,
            showsDictation: false,
            trailingReservedWidth: reserved
        )
        #expect(stackedMax > 0)
        #expect(stackedMax <= 180)
        // Leading (+, @, /) + trailing (send + overlaid mic) + padding + gaps + stackedMax never exceeds containerWidth.
        let occupied = 12 + 4 * PromptComposer.control + 5 * 4 + reserved
        #expect(occupied + stackedMax <= 360)
    }

    /// `PromptComposer`'s trailing reservation scales with Dynamic Type and `shellBaseTypeSize` via the same
    /// `ShellScale` + `Theme.sizeScale` + mic offset math used by `sharedButtons`, keeping `modelButton` clear of the
    /// enlarged `ComposerMicButton` from standard through Accessibility text sizes (#51636).
    @Test func promptComposerTrailingReservationScalesWithDynamicTypeWithoutOverlap() {
        #expect(ShellScale.steppedTypeSize(for: .large) == .xLarge)
        #expect(ShellScale.steppedTypeSize(for: .accessibility5) == .accessibility5)
        #expect(ShellScale.steppedTypeSize(for: .accessibility3, base: .large) == .xLarge)

        let compactReserved = PromptComposer.trailingReservedWidth(for: .xSmall)
        let standardReserved = PromptComposer.trailingReservedWidth(for: .large)
        let largeReserved = PromptComposer.trailingReservedWidth(for: .xxLarge)
        let ax1Reserved = PromptComposer.trailingReservedWidth(for: .accessibility1)
        let ax5Reserved = PromptComposer.trailingReservedWidth(for: .accessibility5)

        // Grows monotonically as Dynamic Type enlarges the mic button, saturating at Theme.sizeScale's 1.6x cap.
        #expect(compactReserved < standardReserved)
        #expect(standardReserved < largeReserved)
        #expect(largeReserved < ax1Reserved)
        #expect(ax1Reserved == ax5Reserved)

        let sizes: [(DynamicTypeSize, DynamicTypeSize?)] = [
            (.xSmall, nil),
            (.large, nil),
            (.xxLarge, nil),
            (.xxxLarge, nil),
            (.accessibility1, nil),
            (.accessibility5, nil),
            (.accessibility5, Theme.interfaceLargestTypeSize),
        ]
        for (size, base) in sizes {
            let reserved = PromptComposer.trailingReservedWidth(for: size, base: base)
            let micLeadingExtent = PromptComposer.overlaidMicLeadingExtent(for: size, base: base)
            // Send control + reserved width always covers the overlaid mic button's full leading extent.
            #expect(PromptComposer.control + reserved >= micLeadingExtent)

            let containerWidth: CGFloat = 360
            let maxTriggerWidth = PromptBar.modelButtonMaxWidth(
                containerWidth: containerWidth,
                controlSize: PromptComposer.control,
                wide: true,
                showsMention: true,
                showsCommand: true,
                showsDictation: false,
                trailingReservedWidth: reserved
            )
            // Model button's trailing edge (after 6pt pad + 3 leading controls + 3 gaps) never crosses the mic's leading edge.
            let modelRightEdge = 6 + 3 * PromptComposer.control + 3 * 4 + maxTriggerWidth
            let micLeftEdge = containerWidth - 6 - micLeadingExtent
            #expect(maxTriggerWidth > 0)
            #expect(modelRightEdge <= micLeftEdge)
        }
    }
}
