import Foundation
import PersonaKit
import PersonaWire

/// Keeps the recent agents' conversations current while the app is open and online, the way an IM client syncs:
/// the hub pushes a tiny "this transcript changed" (each session's `rev`, in the session list and the `revs` event)
/// and the app warms the disk cache of recent chats not retained in memory. A retained hidden chat keeps its covered
/// sequence until it becomes visible again; its subscription then replays what it missed without hidden rendering.
/// Chats on screen are live over their own subscription and are left alone, unless it stops bringing items (`checkStall`).
/// The warming is for a tap in the Agents list, so it runs only while one is in sight (`warmWhileInSight`): on every page
/// it read 7–14 transcripts and rewrote about 0.7 MB of cache a minute on a busy hub (#10582). A chat opened from
/// anywhere else (a notification, a link) opens from its cache and its subscription replays what came after it.
@MainActor
final class AgentSync {
    static let shared = AgentSync()
    private static weak var started: AgentSync?

    /// A newly opened or forgotten chat owns its cache. Do not initialize the warmer just to cancel a pull.
    static func stopDiskPull(_ key: SessionKey) { started?.running[key]?.cancel() }

    static func stopDiskPulls(in groups: Set<String>) {
        guard let started else { return }
        for (key, task) in started.running where groups.contains(key.group) { task.cancel() }
    }

    /// The app's model (the sync scenarios hand it theirs, PersonaTests/Sync).
    var model: () -> AppModel = { AppModel.shared }

    /// Worth keeping current: every live agent, and any session used within this window.
    static let recentWindow: TimeInterval = 24 * 3600
    static let maxSessions = 40
    static let concurrency = 3
    /// A working agent's chat is pulled at most this often (`AgentSyncPacing`, in PersonaKit).
    nonisolated static let workingGap = AgentSyncPacing.workingGap

    private var known: [SessionKey: Int64] = [:]
    /// Each session's rev moves heard here and what its chat's reads cover: a chat on screen whose rev moved since its
    /// newest read was sent may have lost a push (`checkStall`, `AgentSyncPacing.RevReads`).
    private var revReads: [SessionKey: AgentSyncPacing.RevReads] = [:]
    /// What has been pulled, by rev ("<machine>/<session>" → rev); kept across launches, beside the chats' disk cache it
    /// describes (`StateCache`). Not in UserDefaults: it changes with nearly every push, and each write to UserDefaults
    /// draws every `@AppStorage` view in the app again; the Agents list re-laid itself out under the finger
    /// (docs/archive/apple/live-updates.md「Forced refreshes while scrolling」).
    private var synced: [String: Int64]
    private var queue: [SessionKey] = []
    /// The pulls on their way, cancelled when the last Agents list goes out of sight (`stopWarming`).
    private var running: [SessionKey: Task<Void, Never>] = [:]
    /// The Agents lists in sight now (`warmWhileInSight`): hidden chats are pulled only while there is one.
    private var inSight = Set<UUID>()
    var warming: Bool { !inSight.isEmpty }
    private var scheduled = false
    private var lastPull: [SessionKey: Date] = [:]
    /// Chats whose pulls failed in a row: tried again by `AgentSyncPacing.retryAt`, not on every push of any session.
    private var failed: [SessionKey: AgentSyncPacing.Failure] = [:]
    /// When a plan is due for the working agents held back by `workingGap` (nil: none waiting).
    private var replanAt: Date?
    private let saver = Debouncer(.seconds(2))
    private static let stateName = "agent-sync"

    private init() {
        synced = StateCache.load(Self.stateName) ?? [:]
        saved = synced
        // Where it was kept before 2026-11-01: the recent chats are pulled once more.
        UserDefaults.standard.removeObject(forKey: "agentSync.revs")
        Self.started = self
    }

    /// The disk cache was cleared: pull everything recent again.
    func forget() {
        synced = [:]
        save()
        schedule()
    }

    /// A machine's full session list arrived.
    func sessions(_ list: [Session]) {
        for s in list { if let r = s.rev { heard(r, for: s.key) } }
        schedule()
    }

    /// Only some transcripts grew (the light `revs` event).
    func revs(machine: MachineRef, _ changed: [String: Int64]) {
        for (sid, r) in changed { heard(r, for: SessionKey(group: machine.group, machineID: machine.id, sessionID: sid)) }
        schedule()
    }

    /// A session's rev as the hub has it now. The first one heard is no move: a chat's backlog is its baseline.
    private func heard(_ rev: Int64, for key: SessionKey) {
        if let old = known[key], old != rev { revReads[key, default: .init()].moved(at: .now) }
        known[key] = rev
    }

    /// A chat's subscription is being sent (opening it, or again after a reconnect): its backlog holds every line
    /// written by now, which the moves of its rev heard so far were for.
    func subscribing(_ key: SessionKey) {
        revReads[key, default: .init()].subscribed()
    }

    /// Tests only: forget the revs heard and the catch-ups asked, as a fresh launch does. The sync scenarios replay one
    /// case after another for the same session in one process (PersonaTests/Sync), and a catch-up of the case before
    /// would pace the next case's.
    func forgetChatsForTests() {
        known = [:]
        revReads = [:]
        lastCatchUp = [:]
        caughtUpFor = [:]
        stallChecks = [:]
        catchingUp = []
    }

    /// Hidden chats are warmed while the calling task runs: an Agents list in sight, its tab in front and the app active
    /// (`AgentsCoverWatch`, from `.tabActiveTask`). Coming into sight, what moved meanwhile is pulled at once; going out of
    /// it (the task cancelled), nothing more is, and the pulls on their way stop.
    func warmWhileInSight() async {
        let id = UUID() // the task's own: an old task's leaving never takes a newer one's place
        listInSight(id, true)
        while !Task.isCancelled { try? await Task.sleep(for: .seconds(3600)) }
        listInSight(id, false)
    }

    /// An Agents list came into sight (`shown`) or went out of it.
    func listInSight(_ id: UUID, _ shown: Bool) {
        let before = warming
        if shown { inSight.insert(id) } else { inSight.remove(id) }
        guard warming != before else { return }
        #if DEBUG || PERF_SIGNPOST
        PerfTrace.event("Agent sync warming", warming ? "on" : "off")
        #endif
        if warming { plan() } else { stopWarming() }
    }

    /// No list in sight: the plan waiting goes, and so do the pulls on their way (a cancelled one is no failure).
    private func stopWarming() {
        queue = []
        replanAt = nil
        for task in running.values { task.cancel() }
    }

    /// After a burst of events, look once.
    func schedule() {
        guard !scheduled else { return }
        scheduled = true
        Task {
            try? await Task.sleep(for: .milliseconds(300))
            scheduled = false
            plan()
        }
    }

    private func plan() {
        let model = self.model()
        // Each group's agents while its own socket is up (docs/protocol/multi-hub.md).
        let up = Set(model.groupIDs.filter { model.isLive($0) })
        guard !up.isEmpty else { return }
        let cutoff = Date.now.addingTimeInterval(-Self.recentWindow)
        // Sorted by place, not by value: sorting the full `Session` values copied every one of them on each plan, which
        // took 130–265 ms of main thread a minute on a hub with about 230 sessions (#4683).
        let lists = Array(model.sessionsByMachine.values)
        var order: [(at: Date, list: Int, row: Int)] = []
        for (l, rows) in lists.enumerated() {
            for r in rows.indices {
                let at = rows[r].updatedAt ?? .distantPast
                guard up.contains(rows[r].group), rows[r].status != .offline || at > cutoff else { continue }
                order.append((at, l, r))
            }
        }
        order.sort { $0.at > $1.at }
        let recent = order.prefix(Self.maxSessions).map { lists[$0.list][$0.row] }
        var due: [SessionKey] = []
        var later: Date?
        let now = Date.now
        for s in recent {
            checkStall(s.key) // chats on screen only
            guard let rev = known[s.key] ?? s.rev, synced[s.id] != rev else { continue }
            if model.isSubscribed(s.key) {
                synced[s.id] = rev // on screen: its subscription brings what is new
            } else if warming, running[s.key] == nil, canPrefetch(s.key) { // out of sight: pulled once a list is back
                if let failure = failed[s.key], let at = AgentSyncPacing.retryAt(failure, rev: rev, now: now) {
                    if at != .distantFuture { later = min(later ?? at, at) } // refused: its own next push looks again
                } else if let at = Self.heldUntil(working: s.state == .working, lastPull: lastPull[s.key], now: now) {
                    later = min(later ?? at, at)
                } else {
                    due.append(s.key)
                }
            }
        }
        queue = due // newest first; replaces an older plan
        pump()
        save()
        if let later { replan(at: later) }
    }

    private func canPrefetch(_ key: SessionKey) -> Bool {
        let model = self.model()
        return AgentSyncPacing.prefetchAllowed(hasRetainedStore: model.existingChat(key) != nil,
                                               isSubscribed: model.isSubscribed(key))
    }

    /// When a chat with news is pulled (`AgentSyncPacing.heldUntil`).
    nonisolated static func heldUntil(working: Bool, lastPull: Date?, now: Date) -> Date? {
        AgentSyncPacing.heldUntil(working: working, lastPull: lastPull, now: now)
    }

    // MARK: Chats on screen

    /// When each chat on screen last asked for what its subscription lost, the `updatedAt` it asked about, when it is
    /// looked at again, and those asking now (`checkStall`).
    private var lastCatchUp: [SessionKey: Date] = [:]
    private var caughtUpFor: [SessionKey: Date] = [:]
    private var stallChecks: [SessionKey: Date] = [:]
    private var catchingUp = Set<SessionKey>()

    /// A chat on screen whose session is newer than its newest line while nothing came over its subscription for a
    /// while: the stream has stopped (a node whose transcript watch ended, a lost push). Asks for what came after the
    /// chat's `covered` and merges it (`AgentSyncPacing.catchUpAt`); looks again when its quiet or pacing ends. Not while
    /// its group's socket is down (in the background, offline): no push is due then, and the subscription asks for what
    /// it missed (`since_seq`) when the socket is back, whose next list looks again.
    private func checkStall(_ key: SessionKey) {
        let model = self.model()
        guard model.isSubscribed(key), model.isLive(key.group), let store = model.existingChat(key),
              !catchingUp.contains(key)
        else { return }
        let updatedAt = model.latest(key)?.updatedAt // `session(_:)` keeps an older one on purpose
        guard let at = AgentSyncPacing.catchUpAt(updatedAt: updatedAt, newestLine: store.newestLineAt,
                                                rev: revReads[key], lastArrival: store.arrivedAt,
                                                lastPull: lastCatchUp[key], pulledFor: caughtUpFor[key])
        else { return }
        guard at <= .now else { return lookAgain(key, at: at) }
        guard let api = model.api(key.group) else { return }
        lastCatchUp[key] = .now
        catchingUp.insert(key)
        let sent = revReads[key]?.sending ?? 0 // a move heard while this read is on its way is asked about again
        ChatTrace.shared.note(key, "catch up: no items after covered=\(store.stableCovered)")
        Task {
            do {
                // Not asked again for this write once one page held all of it: the write may have added no line. After
                // more pages (`fill`, `reload`, which keep their failures to themselves) or a degraded fallback page,
                // the next look asks once more.
                let result = try await Self.pullInto(store, key, api, model: model)
                recordStallCatchUpResult(result, key: key, sent: sent, updatedAt: updatedAt)
            } catch is CancellationError {
                // Its last visible owner left; the next subscription owns missed-sequence replay.
            } catch {
                ChatTrace.shared.note(key, "catch up failed: \(error.localizedDescription)")
            }
            catchingUp.remove(key)
            checkStall(key) // a newer write meanwhile, or a failure: when to ask again
        }
    }

    private func recordStallCatchUpResult(_ result: (gap: ChatStore.Gap, fallback: Bool), key: SessionKey, sent: Int, updatedAt: Date?) {
        guard !result.fallback else { return }
        revReads[key, default: .init()].answered(sent)
        if result.gap == .none { caughtUpFor[key] = updatedAt }
    }

    #if DEBUG
    /// Tests only: drives one visible-chat stall pull directly without waiting for `staleQuiet`, returning whether
    /// `revReads` remains unread and whether `caughtUpFor` was stamped.
    func catchUpVisibleForTests(_ key: SessionKey) async throws -> (revUnread: Bool, caughtUpFor: Date?) {
        let model = self.model()
        guard let store = model.existingChat(key), let api = model.api(key.group) else {
            return (revReads[key]?.unread ?? false, caughtUpFor[key])
        }
        let updatedAt = model.latest(key)?.updatedAt
        let sent = revReads[key]?.sending ?? 0
        let result = try await Self.pullInto(store, key, api, model: model)
        recordStallCatchUpResult(result, key: key, sent: sent, updatedAt: updatedAt)
        return (revReads[key]?.unread ?? false, caughtUpFor[key])
    }
    #endif

    /// Looks at a chat on screen again at `date`: one wait per chat, the earliest wins.
    private func lookAgain(_ key: SessionKey, at date: Date) {
        if let due = stallChecks[key], due <= date { return }
        stallChecks[key] = date
        Task {
            try? await Task.sleep(for: .seconds(max(date.timeIntervalSinceNow, 0.05)))
            guard stallChecks[key] == date else { return }
            stallChecks[key] = nil
            checkStall(key)
        }
    }

    private func replan(at date: Date) {
        if let replanAt, replanAt <= date { return }
        replanAt = date
        Task {
            try? await Task.sleep(for: .seconds(max(date.timeIntervalSinceNow, 0.05)))
            guard replanAt == date else { return }
            replanAt = nil
            plan()
        }
    }

    private func pump() {
        while warming, running.count < Self.concurrency, !queue.isEmpty {
            let key = queue.removeFirst()
            guard let rev = known[key], canPrefetch(key) else { continue }
            let pulledBefore = lastPull[key]
            lastPull[key] = .now
            running[key] = Task {
                let outcome = await pull(key)
                running[key] = nil
                switch outcome {
                case .pulled:
                    failed[key] = nil
                    synced[key.path] = rev // `Session.id` of the same session
                    save()
                case .failed(let refused):
                    let failure = failed[key]?.again(at: .now, refusedAt: refused ? rev : nil)
                        ?? AgentSyncPacing.Failure(count: 1, at: .now, refusedAt: refused ? rev : nil)
                    failed[key] = failure
                    if let at = AgentSyncPacing.retryAt(failure, rev: rev, now: .now), at != .distantFuture { replan(at: at) }
                case .skipped:
                    break
                case .stopped:
                    // Not pulled: a working agent's next pull is not held for `workingGap` by this one, and a list back
                    // in sight meanwhile (which skipped it as running) has it looked at again.
                    lastPull[key] = pulledBefore
                    if warming { schedule() }
                }
                pump()
            }
        }
    }

    /// What the file holds once the write waiting in `saver` is done: every plan saves, and most plans change nothing
    /// (#4684).
    private var saved: [String: Int64]?

    private func save() {
        guard synced != saved else { return }
        let snapshot = synced
        saved = snapshot
        saver.run { StateCache.save(Self.stateName, snapshot) }
    }

    private enum PullOutcome {
        case pulled
        /// refused: the hub answered the request with a 4xx (`AgentSyncPacing.refused`), not a passing failure.
        case failed(refused: Bool)
        /// Not pulled, and not a failure: the chat was retained or subscribed meanwhile (`canPrefetch`).
        case skipped
        /// Cancelled on its way: the last Agents list went out of sight (`stopWarming`). Not a failure either.
        case stopped
    }

    /// Brings one session up to date. A failure is tried again after a back-off, one the hub refused once its
    /// transcript changes (`AgentSyncPacing.retryAt`): a runtime that refuses a session's page was asked again on
    /// every push of any session, dozens of times a minute.
    private func pull(_ key: SessionKey) async -> PullOutcome {
        let model = self.model()
        guard !Task.isCancelled else { return .stopped }
        guard canPrefetch(key) else { return .skipped }
        guard let api = model.api(key.group) else { return .failed(refused: false) }

        do {
            let synced = try await pullToDisk(key, api, cacheFolder: model.stateFolder, foldBackground: model.requestsBackgroundFolds(key))
            return synced ? .pulled : .skipped
        } catch let error where Task.isCancelled || error.isCancellation {
            return .stopped
        } catch let e as APIError {
            return .failed(refused: AgentSyncPacing.refused(status: e.status))
        } catch {
            return .failed(refused: false)
        }
    }

    /// A store in memory: what came after its `stableCovered` goes into it (filling a hole, or starting over, when the
    /// batch says so). Returns what the first batch left to do and whether it was a degraded fallback snapshot.
    @discardableResult
    private static func pullInto(_ store: ChatStore, _ key: SessionKey, _ api: APIClient, model: AppModel) async throws -> (gap: ChatStore.Gap, fallback: Bool) {
        // Queued work and every follow-up page share the same visibility and store-identity fence.
        let shouldApply: @MainActor () -> Bool = { model.isSubscribed(key) && model.existingChat(key) === store }
        guard shouldApply() else { throw CancellationError() }
        let afterSeq = store.stableCovered
        #if DEBUG && os(iOS)
        ProductionContinuityShadow.shared.recordAfterCursor(afterSeq, for: store)
        #endif
        let r = try await api.items(key, afterSeq: afterSeq)
        guard shouldApply() else { throw CancellationError() }
        let coveredBefore = store.covered
        let moreAfter = r.moreAfter == true
        let isFallback = r.fallback == true
        let contiguousMore = moreAfter && r.span.from.map { $0 <= coveredBefore } == true
        let gap = model.applyPrefetch(store, items: r.items, span: r.span, moreAfter: moreAfter, fallback: isFallback)
        var sawFallback = isFallback
        switch gap {
        case .none: break
        case .fill:
            let nextAfter: Int?
            if contiguousMore, let to = r.span.to {
                if store.committedToSeq != nil {
                    nextAfter = to > afterSeq ? to : store.stableCovered
                } else {
                    nextAfter = max(to, store.stableCovered)
                }
            } else {
                nextAfter = nil
            }
            if await model.fillCheckingFallback(key, startingAfter: nextAfter, shouldApply: shouldApply) {
                sawFallback = true
            }
        case .reload:
            if await model.reloadCheckingFallback(key, shouldApply: shouldApply) {
                sawFallback = true
            }
        }
        return (gap, sawFallback)
    }

    private nonisolated enum DiskLatestOutcome: Sendable {
        case unchanged
        case remove
        case save(ChatCache.Snapshot)
    }

    /// No store in memory: update the disk cache the chat will open from (decoding and writing off the main thread).
    /// What comes after the cache's `covered` is added when it continues it; anything else (a capped catch-up, a
    /// replaced transcript) writes the latest page instead. Not cancelled once it writes: a file is never left half done.
    /// Returns `false` when the hub serves a degraded fallback page that must neither overwrite disk cache nor advance `synced`.
    private func pullToDisk(_ key: SessionKey, _ api: APIClient, cacheFolder: URL?, foldBackground: Bool) async throws -> Bool {
        let (cached, hasFile) = await withCheckedContinuation { continuation in
            CacheWrites.enqueue {
                let entry = ChatCache.load(key, in: cacheFolder)
                let exists = entry != nil || ChatCache.hasCacheFile(key, in: cacheFolder)
                continuation.resume(returning: (entry, exists))
            }
        }
        try checkDiskPull(key, api)
        if let cached, let covered = cached.covered ?? cached.items.last?.seq {
            let r = try await api.items(key, afterSeq: covered)
            guard r.fallback != true else { return false }
            let sameFile = r.clearFloorSeq == cached.clearFloorSeq &&
                (r.history == nil || cached.history == nil || r.history == cached.history)
            if sameFile && r.moreAfter != true && (r.fromSeq ?? covered) <= covered {
                if r.items.isEmpty && r.toSeq == nil && r.committedToSeq == nil { return true }
                let snapshot = await Task.detached(priority: .utility) {
                    () -> (items: [Item], hasMore: Bool, history: String?, covered: Int)? in
                    let have = Set(cached.items.map(\.id))
                    let all = ChatStore.ordered(cached.items + ChatStore.withImageRefs(r.items, key).filter { !have.contains($0.id) })
                    let rawCovered = max(covered, r.toSeq ?? all.last?.seq ?? covered)
                    let committed = ChatCache.committedSnapshot(
                        items: all, hasMore: cached.hasMore, history: r.history ?? cached.history,
                        covered: rawCovered, committedToSeq: r.committedToSeq, clearFloorSeq: cached.clearFloorSeq
                    )
                    let window = ChatCache.continuousWindow(committed.items)
                    let hasMore = committed.hasMore || window.trimmed || window.items.count < committed.items.count
                    let nextCovered = committed.covered ?? rawCovered
                    // With nothing new to show and no cursor pullback, the next read can safely replay from disk.
                    guard !Self.unchanged(cached, items: window.items, hasMore: hasMore, history: committed.history,
                                          covered: nextCovered, allowForwardCoveredSkip: true) else { return nil }
                    return (window.items, hasMore, committed.history, nextCovered)
                }.value
                try checkDiskPull(key, api)
                guard let snapshot else { return true }
                ChatCache.queueSave(key, items: snapshot.items, hasMore: snapshot.hasMore, history: snapshot.history,
                                    covered: snapshot.covered, clearFloorSeq: cached.clearFloorSeq, in: cacheFolder)
                await CacheWrites.drain()
                return true
            }
        }
        let page = try await api.items(key, beforeSeq: nil, foldBackground: foldBackground)
        guard page.fallback != true else { return false }
        let outcome = await Task.detached(priority: .utility) { () -> DiskLatestOutcome in
            let items = ChatStore.withImageRefs(page.items, key)
            let committed = ChatCache.committedSnapshot(
                items: items, hasMore: page.hasMore, history: page.history,
                covered: page.toSeq, committedToSeq: page.committedToSeq,
                clearFloorSeq: page.clearFloorSeq
            )
            guard !committed.items.isEmpty || committed.clearFloorSeq != nil else {
                return hasFile ? .remove : .unchanged
            }
            if let cached, cached.clearFloorSeq == committed.clearFloorSeq,
               Self.unchanged(cached, items: committed.items, hasMore: committed.hasMore, history: committed.history,
                              covered: committed.covered, allowForwardCoveredSkip: false) {
                return .unchanged
            }
            return .save(committed)
        }.value
        try checkDiskPull(key, api)
        switch outcome {
        case .unchanged:
            return true
        case .remove:
            ChatCache.queueRemoval(group: key.group, key: key, in: cacheFolder)
            await CacheWrites.drain()
            return true
        case .save(let snapshot):
            ChatCache.queueSave(key, items: snapshot.items, hasMore: snapshot.hasMore, history: snapshot.history, covered: snapshot.covered,
                                clearFloorSeq: snapshot.clearFloorSeq, in: cacheFolder)
            await CacheWrites.drain()
            return true
        }
    }

    private func checkDiskPull(_ key: SessionKey, _ api: APIClient) throws {
        try Task.checkCancellation()
        guard canPrefetch(key), api.sameSettingsScope(as: model().api(key.group)) else { throw CancellationError() }
    }

    /// What the chat would show from the cache is what it shows already (#10582): a pull whose lines were all there, or
    /// none of whose lines show, rewrote the whole file (a working agent's last two turns, 120–175 KB) for nothing.
    /// Incremental pulls still skip strictly forward `covered` advances with identical visible items, while any
    /// watermark pullback (`covered < cached.covered`) or authoritative latest-page `covered` change always writes.
    private nonisolated static func unchanged(
        _ cached: (items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?),
        items: [Item], hasMore: Bool, history: String?, covered: Int?, allowForwardCoveredSkip: Bool
    ) -> Bool {
        guard cached.hasMore == hasMore && cached.history == history && cached.items == items else { return false }
        if allowForwardCoveredSkip, let oldCovered = cached.covered, let newCovered = covered {
            return oldCovered <= newCovered
        }
        return cached.covered == covered
    }
}
