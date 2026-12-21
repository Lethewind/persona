#if os(iOS)
import Foundation
import HealthKit
import Observation
import os

@Observable
final class WorkoutReports {
    static let shared = WorkoutReports()
    private nonisolated static let log = Logger(subsystem: "persona", category: "workout-reports")
    private let health = HKHealthStore()
    private let file: URL
    private let backgroundDeliveryEnabled: Bool
    private let hooksOverride: PlatformHooks?
    private var state: State
    private(set) var busy = false
    private(set) var loadError: String?
    private var settingError: String?
    private var settingErrorScope: HubScope?
    private(set) var backgroundRefused = false
    private var observer: HKObserverQuery?
    private var observerScope: HubScope?
    private var observerID: UUID?
    var observerActive: Bool { observerID != nil }
    private var activeScope: HubScope?
    private var refreshRequested = false
    private(set) var scheduledRefresh: Task<Void, Never>?
    private let resetKey: String
    private var generation = 0

    static var deliversInBackground: Bool {
        (Bundle.main.object(forInfoDictionaryKey: "PersonaHealthBackgroundDelivery") as? String)?.uppercased() == "YES"
    }

    var immediate: Bool { backgroundDeliveryEnabled && !backgroundRefused }

    nonisolated struct HubScope: Hashable, Codable, Sendable {
        let group: String
        let hubID: String
    }

    nonisolated struct ServerState: Codable, Equatable, Sendable {
        var enabledAt: Date?
        var group: String
        var hubID: String
        var anchor: Data?
        var pending: [Report] = []
        var lastError: String?

        var scope: HubScope {
            HubScope(group: group, hubID: hubID)
        }
    }

    nonisolated struct LegacyState: Codable, Equatable, Sendable {
        var enabledAt: Date?
        var group: String = ""
        var anchor: Data?
        var pending: [Report] = []
    }

    nonisolated struct State: Codable, Equatable, Sendable {
        var servers: [ServerState] = []
        var legacy: LegacyState? = nil

        enum CodingKeys: String, CodingKey {
            case servers
            case legacy
            case enabledAt
            case group
            case anchor
            case pending
        }

        init(servers: [ServerState] = [], legacy: LegacyState? = nil) {
            self.servers = servers
            self.legacy = legacy
        }

        init(from decoder: Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            if container.contains(.servers) || container.contains(.legacy) {
                let decodedServers = try container.decodeIfPresent([ServerState].self, forKey: .servers) ?? []
                servers = decodedServers.filter { entry in
                    !entry.hubID.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                }
                legacy = try container.decodeIfPresent(LegacyState.self, forKey: .legacy)
            } else {
                servers = []
                legacy = try LegacyState(from: decoder)
            }
        }

        func encode(to encoder: Encoder) throws {
            var container = encoder.container(keyedBy: CodingKeys.self)
            try container.encode(servers, forKey: .servers)
            try container.encodeIfPresent(legacy, forKey: .legacy)
        }
    }

    struct PlatformHooks {
        var isHealthDataAvailable: () -> Bool
        var requestAuthorization: () async throws -> Void
        var askForNewTypes: () async -> Void
        var readWorkouts: (Date, Data?) async throws -> (reports: [Report], nextAnchor: Data?)
        var startObserver: (@escaping @MainActor () async -> Void) -> Bool
        var stopObserver: () -> Void
    }

    typealias HeartRate = WorkoutHeartRate
    nonisolated struct Report: Codable, Equatable, Sendable {
        let id: String
        let title: String
        let activity: String
        let source: String
        let start: Date
        let end: Date
        let enabled_at: Date
        let duration: Double
        let distance: Double?
        let energy: Double?
        let heart_rate: [HeartRate]
        var elevation_gain: Double? = nil
        var heart_rate_avg: Double? = nil
        var heart_rate_max: Double? = nil
        var splits: [WorkoutSplit]? = nil
    }

    init(folder: URL? = nil, deliversInBackground: Bool? = nil, hooks: PlatformHooks? = nil) {
        let root = folder ?? URL.applicationSupportDirectory.appending(path: "WorkoutReports")
        file = root.appending(path: "state.json")
        resetKey = "WorkoutReports.reset." + root.lastPathComponent
        backgroundDeliveryEnabled = deliversInBackground ?? Self.deliversInBackground
        hooksOverride = hooks
        do {
            guard !UserDefaults.standard.bool(forKey: resetKey) else {
                throw CocoaError(.fileReadUnknown)
            }
            state = FileManager.default.fileExists(atPath: file.path)
                ? try JSON.decoder.decode(State.self, from: Data(contentsOf: file))
                : State()
        } catch {
            state = State()
            loadError = String(localized: "Couldn't read workout report settings. Turn the feature on again to start fresh.")
        }
    }

    func verifiedScope(for model: AppModel) -> HubScope? {
        guard let activeHub = model.hub, !activeHub.isDemo,
              activeHub.surfaceCapabilitiesConfig == activeHub.config else { return nil }
        guard let rawHubID = activeHub.hello.hubID?.trimmingCharacters(in: .whitespacesAndNewlines),
              !rawHubID.isEmpty else { return nil }
        return HubScope(group: activeHub.group, hubID: rawHubID)
    }

    func isEnabled(for model: AppModel) -> Bool {
        guard let scope = verifiedScope(for: model) else { return false }
        return serverState(for: scope)?.enabledAt != nil
    }

    func canToggle(for model: AppModel) -> Bool {
        !busy && verifiedScope(for: model) != nil
    }

    func error(for model: AppModel) -> String? {
        if let loadError { return loadError }
        guard let scope = verifiedScope(for: model) else { return nil }
        if settingErrorScope == scope, let settingError { return settingError }
        guard let entry = serverState(for: scope), entry.enabledAt != nil else { return nil }
        return entry.lastError
    }

    func snapshot() -> State {
        state
    }

    private func serverState(for scope: HubScope, in source: State? = nil) -> ServerState? {
        let candidateState = source ?? state
        return candidateState.servers.first { entry in entry.scope == scope }
    }

    private func upsert(_ entry: ServerState, in target: inout State) {
        if let existingIndex = target.servers.firstIndex(where: { item in item.scope == entry.scope }) {
            target.servers[existingIndex] = entry
        } else {
            target.servers.append(entry)
        }
    }

    private func removeServer(scope: HubScope, in target: inout State) {
        target.servers.removeAll { item in item.scope == scope }
    }

    private func save(_ next: State) throws {
        try FileManager.default.createDirectory(at: file.deletingLastPathComponent(), withIntermediateDirectories: true)
        try JSON.encoder.encode(next).write(to: file, options: [.atomic, .completeFileProtection])
        state = next
        if UserDefaults.standard.bool(forKey: resetKey) {
            UserDefaults.standard.removeObject(forKey: resetKey)
        }
    }

    func setEnabled(_ enabled: Bool, model: AppModel) async {
        guard !busy, let targetScope = verifiedScope(for: model) else { return }
        generation += 1
        let expectedGeneration = generation
        busy = true
        defer { finishWork(model: model) }
        if settingErrorScope == targetScope {
            settingError = nil
            settingErrorScope = nil
        }
        do {
            if enabled {
                let available = hooksOverride?.isHealthDataAvailable() ?? HKHealthStore.isHealthDataAvailable()
                guard available else { return }
                if let hooks = hooksOverride {
                    try await hooks.requestAuthorization()
                } else {
                    try await health.requestAuthorization(toShare: [], read: WorkoutReader.readTypes)
                }
                guard generation == expectedGeneration, verifiedScope(for: model) == targetScope else { return }
                let updatedEntry = ServerState(
                    enabledAt: Date(),
                    group: targetScope.group,
                    hubID: targetScope.hubID,
                    anchor: nil,
                    pending: [],
                    lastError: nil
                )
                var nextState = state
                upsert(updatedEntry, in: &nextState)
                try save(nextState)
                loadError = nil
            } else {
                var nextState = state
                removeServer(scope: targetScope, in: &nextState)
                revoke(nextState)
            }
            syncObservation(for: model)
        } catch {
            if generation == expectedGeneration, verifiedScope(for: model) == targetScope {
                settingError = error.localizedDescription
                settingErrorScope = targetScope
            }
        }
    }

    private func finishWork(model: AppModel) {
        busy = false
        if refreshRequested { scheduleRefresh(model: model) }
    }

    private func scheduleRefresh(model: AppModel) {
        refreshRequested = false
        guard isEnabled(for: model) else { return }
        if busy {
            refreshRequested = true
            return
        }
        scheduledRefresh?.cancel()
        scheduledRefresh = Task { [weak self, weak model] in
            guard let self, let model, !Task.isCancelled else { return }
            await self.refresh(model: model)
        }
    }

    func handleHubChanged(model: AppModel) {
        generation += 1
        syncObservation(for: model)
        scheduleRefresh(model: model)
    }

    func handleHello(model: AppModel) {
        if activeScope != verifiedScope(for: model) { generation += 1 }
        syncObservation(for: model)
        scheduleRefresh(model: model)
    }

    private func revoke(_ next: State) {
        state = next
        do {
            try save(next)
            loadError = nil
        } catch {
            UserDefaults.standard.set(true, forKey: resetKey)
            loadError = String(localized: "Couldn't read workout report settings. Turn the feature on again to start fresh.")
        }
    }

    func forgetGroups(_ groups: Set<String>, model: AppModel, removing member: PairedHub? = nil) {
        guard !groups.isEmpty else { return }
        generation += 1
        let matches: (HubScope) -> Bool = { scope in
            guard groups.contains(scope.group) else { return false }
            guard let member else { return true }
            if let identity = member.hubID?.trimmingCharacters(in: .whitespacesAndNewlines), !identity.isEmpty {
                return scope.hubID == identity
            }
            return !model.registry.hubs.contains { other in
                other.id != member.id && other.group == scope.group && other.hubID == scope.hubID
            }
        }
        if let settingErrorScope, matches(settingErrorScope) {
            settingError = nil
            self.settingErrorScope = nil
        }
        var next = state
        next.servers.removeAll { matches($0.scope) }
        if member == nil, let legacy = next.legacy, groups.contains(legacy.group) { next.legacy = nil }
        if next != state || loadError != nil { revoke(next) }
        syncObservation(for: model)
    }

    func forgetAll() {
        generation += 1
        refreshRequested = false
        scheduledRefresh?.cancel()
        settingError = nil
        settingErrorScope = nil
        activeScope = nil
        stopObserving()
        revoke(State())
    }

    func syncObservation(for model: AppModel) {
        activeScope = verifiedScope(for: model)
        let desired = backgroundDeliveryEnabled && isEnabled(for: model) ? activeScope : nil
        if observerScope != desired { stopObserving() }
        guard let desired, !observerActive else { return }
        let available = hooksOverride?.isHealthDataAvailable() ?? HKHealthStore.isHealthDataAvailable()
        guard available else { return }
        let identifier = UUID()
        observerID = identifier
        observerScope = desired
        if let hooks = hooksOverride {
            let started = hooks.startObserver { [weak self, weak model] in
                guard let self, let model, self.observerID == identifier else { return }
                await self.refresh(model: model)
            }
            if !started {
                observerID = nil
                observerScope = nil
            }
            return
        }
        let query = HKObserverQuery(sampleType: HKObjectType.workoutType(), predicate: nil) { @Sendable [weak self, weak model] _, completion, failure in
            let done = WakeDone(completion)
            if let failure { Self.log.error("workout observer failed: \(failure.localizedDescription, privacy: .public)") }
            Task { @MainActor in
                defer { done.call() }
                guard let self, let model, self.observerID == identifier else { return }
                await self.refresh(model: model)
            }
        }
        observer = query
        health.execute(query)
        health.enableBackgroundDelivery(for: HKObjectType.workoutType(), frequency: .immediate) { @Sendable [weak self] ok, failure in
            if !ok { Self.log.error("background delivery refused: \(failure?.localizedDescription ?? "no reason", privacy: .public)") }
            Task { @MainActor in
                guard let self, self.observerID == identifier else { return }
                self.backgroundRefused = !ok
            }
        }
    }

    private func stopObserving() {
        guard observerActive else { return }
        observerID = nil
        observerScope = nil
        backgroundRefused = false
        if let hooks = hooksOverride {
            hooks.stopObserver()
            return
        }
        guard let activeObserver = observer else { return }
        health.stop(activeObserver)
        observer = nil
        health.disableBackgroundDelivery(for: HKObjectType.workoutType()) { @Sendable _, _ in }
    }

    func refresh(model: AppModel) async {
        if busy {
            refreshRequested = isEnabled(for: model)
            return
        }
        guard let targetScope = verifiedScope(for: model),
              let activeHub = model.hub,
              let initialEntry = serverState(for: targetScope),
              let enabledAt = initialEntry.enabledAt else { return }
        let runGeneration = generation
        let hubAPI = activeHub.api
        let isStillAuthorized: @MainActor () -> Bool = { [weak self, weak model] in
            guard let self, let model else { return false }
            guard self.generation == runGeneration else { return false }
            guard self.verifiedScope(for: model) == targetScope,
                  model.hub === activeHub, activeHub.config == hubAPI.config else { return false }
            guard let liveEntry = self.serverState(for: targetScope),
                  liveEntry.enabledAt == enabledAt else { return false }
            return true
        }
        busy = true
        defer { finishWork(model: model) }
        do {
            var skippedCount = try await upload(for: targetScope, api: hubAPI, isAuthorized: isStillAuthorized)
            guard isStillAuthorized() else { return }
            if let hooks = hooksOverride {
                await hooks.askForNewTypes()
            } else {
                await WorkoutReader.askForNewTypes()
            }
            guard isStillAuthorized() else { return }
            guard let entryBeforeRead = serverState(for: targetScope),
                  entryBeforeRead.enabledAt == enabledAt else { return }
            let readResult = try await readReports(since: enabledAt, anchorData: entryBeforeRead.anchor)
            guard isStillAuthorized() else { return }
            if !readResult.reports.isEmpty || readResult.nextAnchor != entryBeforeRead.anchor {
                var nextState = state
                guard var liveEntry = serverState(for: targetScope, in: nextState),
                      liveEntry.enabledAt == enabledAt else { return }
                liveEntry.pending.append(contentsOf: readResult.reports)
                liveEntry.anchor = readResult.nextAnchor
                upsert(liveEntry, in: &nextState)
                try save(nextState)
            }
            guard isStillAuthorized() else { return }
            skippedCount += try await upload(for: targetScope, api: hubAPI, isAuthorized: isStillAuthorized)
            guard isStillAuthorized() else { return }
            var finalState = state
            guard var finalEntry = serverState(for: targetScope, in: finalState),
                  finalEntry.enabledAt == enabledAt else { return }
            finalEntry.lastError = skippedCount == 0
                ? nil
                : String(localized: "Some workouts were skipped because the hub couldn't accept their data. Later workouts are still reported.")
            upsert(finalEntry, in: &finalState)
            try save(finalState)
        } catch {
            guard isStillAuthorized() else { return }
            var failedState = state
            guard var failedEntry = serverState(for: targetScope, in: failedState),
                  failedEntry.enabledAt == enabledAt else { return }
            failedEntry.lastError = error.localizedDescription
            upsert(failedEntry, in: &failedState)
            try? save(failedState)
        }
    }

    func upload(
        for scope: HubScope,
        api: APIClient,
        isAuthorized: @MainActor () -> Bool
    ) async throws -> Int {
        var skippedCount = 0
        while isAuthorized(), let report = serverState(for: scope)?.pending.first {
            var destination = api
            if let resolve = api.requestRoute {
                let route = try await resolve()
                guard isAuthorized(), route == nil || route == api.config else { return skippedCount }
                destination.requestRoute = nil
            }
            do {
                _ = try await destination.request("POST", "/api/v1/assistant/health/workouts", body: report, followRedirects: false)
            } catch let apiError as APIError where [400, 413, 422].contains(apiError.status) {
                Self.log.error("hub rejected a workout report (HTTP \(apiError.status)): \(apiError.message, privacy: .public)")
                skippedCount += 1
            }
            guard isAuthorized() else { return skippedCount }
            var nextState = state
            guard var liveEntry = serverState(for: scope, in: nextState),
                  !liveEntry.pending.isEmpty else { return skippedCount }
            liveEntry.pending.removeFirst()
            upsert(liveEntry, in: &nextState)
            try save(nextState)
        }
        return skippedCount
    }

    private func readReports(since: Date, anchorData: Data?) async throws -> (reports: [Report], nextAnchor: Data?) {
        if let hooks = hooksOverride {
            return try await hooks.readWorkouts(since, anchorData)
        }
        let anchor = try anchorData.map { encoded in
            try NSKeyedUnarchiver.unarchivedObject(ofClass: HKQueryAnchor.self, from: encoded)
        } ?? nil
        let (workouts, nextAnchor) = try await read(since: since, anchor: anchor)
        var collected: [Report] = []
        for workout in workouts where workout.startDate >= since && workout.duration >= 600 && workout.endDate <= Date() && workout.endDate.timeIntervalSince(workout.startDate) <= 7 * 86400 {
            let rates = try await WorkoutReader.heartRates(workout)
            let rate = WorkoutReader.heartRate(workout)
            let splits = (try? await WorkoutReader.splits(workout)) ?? []
            collected.append(Report(
                id: workout.uuid.uuidString,
                title: String(localized: "Workout report"),
                activity: WorkoutReader.activityName(workout.workoutActivityType),
                source: workout.sourceRevision.source.name,
                start: workout.startDate,
                end: workout.endDate,
                enabled_at: since,
                duration: workout.duration,
                distance: WorkoutReader.distance(workout),
                energy: WorkoutReader.energy(workout),
                heart_rate: rates,
                elevation_gain: WorkoutReader.elevationGain(workout),
                heart_rate_avg: rate?.average,
                heart_rate_max: rate?.maximum,
                splits: splits.isEmpty ? nil : splits
            ))
        }
        let encodedAnchor = try nextAnchor.map { value in
            try NSKeyedArchiver.archivedData(withRootObject: value, requiringSecureCoding: true)
        }
        return (reports: collected, nextAnchor: encodedAnchor)
    }

    private nonisolated final class WakeDone: @unchecked Sendable {
        private let completion: () -> Void
        init(_ completion: @escaping () -> Void) { self.completion = completion }
        func call() { completion() }
    }

    private func read(since: Date, anchor: HKQueryAnchor?) async throws -> ([HKWorkout], HKQueryAnchor?) {
        try await withCheckedThrowingContinuation { continuation in
            let predicate = HKQuery.predicateForSamples(withStart: since, end: nil, options: .strictStartDate)
            let query = HKAnchoredObjectQuery(type: HKObjectType.workoutType(), predicate: predicate, anchor: anchor, limit: 50) {
                _, samples, _, next, error in
                if let error { continuation.resume(throwing: error) }
                else { continuation.resume(returning: (samples as? [HKWorkout] ?? [], next)) }
            }
            health.execute(query)
        }
    }
}
#endif
import PersonaWire
