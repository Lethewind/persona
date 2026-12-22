import Foundation
import Observation
import os
import PersonaWire

/// One tool invocation with its result, as shown in a chat.
nonisolated struct ToolCall: Identifiable, Hashable, Sendable {
    var use: Item
    var result: Item?
    var images: [ImagePayload] = []
    var results: [Item] = []
    var agentStatus: String?
    var toolViews: [ExtensionView] = []

    var id: String { use.id }
    var name: String { folded?.name ?? use.toolName ?? "tool" }
    var input: JSONValue { folded?.input ?? use.toolInput ?? .object([:]) }
    private var folded: (name: String, input: JSONValue)? {
        HubNaming.foldedPersonaTool(use.toolName, input: use.toolInput)
    }
    var isRunning: Bool {
        if let agentStatus { return !SubagentDelivery.isTerminal(agentStatus) }
        return result == nil
    }
    var isError: Bool { agentStatus == "failed" || agentStatus == "error" || (result?.isError ?? false) }
    /// What it came to, when the node said (`ToolOutcome`).
    var outcome: ToolOutcome? { result?.outcome }
    /// An error that is not the call being denied, refused or interrupted: what it ran failed. The red a row and its
    /// chip turn; `isError` still says the model got an error back.
    var failed: Bool { isError && !(outcome?.stopped ?? false) }
}

nonisolated extension ChatRow {
    /// The item of a user input row, including image-only messages.
    var userInput: Item? {
        switch self {
        case .user(let i): i
        case .image(let i) where i.role == "user" && i.toolUseID == nil: i
        default: nil
        }
    }

    var isUserInput: Bool { userInput != nil }
}

nonisolated enum ChatRow: Identifiable, Hashable, Sendable {
    case user(Item)
    case assistant(Item)
    case thinking(Item)
    case tools([ToolStep])
    case notice(Item)
    case image(Item)
    case recap(Item)
    /// A server-side cross-turn background fold placeholder (`Item.fold.scope == "background"`): one compact row
    /// between exchanges, expanded on demand.
    case backgroundFold(Item)

    /// An answer or a notice that may be a model API error (`APIErrorInfo` decides).
    var errorCandidate: Item? {
        switch self {
        case .assistant(let i), .notice(let i): i
        default: nil
        }
    }

    var id: String {
        switch self {
        case .user(let i), .assistant(let i), .thinking(let i), .notice(let i), .image(let i), .recap(let i), .backgroundFold(let i): i.id
        case .tools(let steps): "tools-" + (steps.first?.id ?? "")
        }
    }
}

nonisolated extension ChatRow {
    var firstTS: Date? {
        switch self {
        case .user(let i), .assistant(let i), .thinking(let i), .notice(let i), .image(let i), .recap(let i): i.ts
        case .backgroundFold(let i): i.ts
        case .tools(let steps): steps.lazy.compactMap(\.firstTS).first
        }
    }
    var lastTS: Date? {
        switch self {
        case .user(let i), .assistant(let i), .thinking(let i), .notice(let i), .image(let i), .recap(let i): i.ts
        case .backgroundFold(let i): i.fold?.until ?? i.ts
        case .tools(let steps): steps.reversed().lazy.compactMap(\.lastTS).first
        }
    }
}

/// A step inside a run of tool activity: a call, a thought between calls, or a run of them the page left out
/// (`Item.fold`, fetched when the work line is opened).
nonisolated enum ToolStep: Identifiable, Hashable, Sendable {
    case call(ToolCall)
    case thought(Item)
    case folded(Item)
    /// A plan result whose tool call is outside the loaded work. It has no visible tool row.
    case planResult(Item)

    var id: String {
        switch self {
        case .call(let c): c.id
        case .thought(let i), .folded(let i), .planResult(let i): i.id
        }
    }
    var firstTS: Date? {
        switch self {
        case .call(let c): c.use.ts
        case .thought(let i), .folded(let i), .planResult(let i): i.ts
        }
    }
    var lastTS: Date? {
        switch self {
        case .call(let c): c.result?.ts ?? c.use.ts
        case .thought(let i), .planResult(let i): i.ts
        case .folded(let i): i.fold?.until ?? i.ts
        }
    }
    /// Tool calls and thoughts in it (a fold counts what it stands for).
    var tools: Int {
        switch self {
        case .call: 1
        case .thought, .planResult: 0
        case .folded(let i): i.fold?.tools ?? 0
        }
    }
    var thoughts: Int {
        switch self {
        case .call, .planResult: 0
        case .thought: 1
        case .folded(let i): i.fold?.thoughts ?? 0
        }
    }
}

/// One exchange: what the user said (including messages queued while the agent worked), everything the agent did,
/// and its final answer. Finished turns render as messages → one folded "process" row → the answer.
nonisolated struct Turn: Identifiable, Hashable, Sendable {
    var id: String
    var users: [ChatRow] = []
    var process: [ChatRow] = []
    var answer: ChatRow?
    var trailing: [ChatRow] = [] // notices that belong to the turn (e.g. "interrupted")
    /// The background task that woke the idle agent for this exchange (its notice, or a subagent's report): the row it
    /// opens with. Empty when a message opened it.
    var wakes: [Item] = []
    /// Everything the agent did in arrival order, answer included.
    var steps: [ChatRow] = []
    /// Messages and steps in arrival order (how the running turn is shown: input sent mid-turn stays where it was sent).
    var ordered: [ChatRow] = []

    /// From the first message to the last thing the agent did ("Worked 5 min 12 s").
    var startedAt: Date? { (users + steps).lazy.compactMap(\.firstTS).first }
    var endedAt: Date? { (steps + trailing).reversed().lazy.compactMap(\.lastTS).first }

    var toolCount: Int {
        process.reduce(0) { n, r in
            if case .tools(let steps) = r { return n + steps.reduce(0) { $0 + $1.tools } }
            return n
        }
    }
    var thoughtCount: Int {
        process.reduce(0) { n, r in
            switch r {
            case .thinking: return n + 1
            case .tools(let steps): return n + steps.reduce(0) { $0 + $1.thoughts }
            default: return n
            }
        }
    }
    var interimCount: Int { process.filter { if case .assistant = $0 { true } else { false } }.count }
}

nonisolated enum SubagentDelivery {
    static func isTerminal(_ status: String?) -> Bool {
        switch status {
        case "completed", "failed", "error", "killed", "stopped": true
        default: false
        }
    }

    static func isReceipt(_ item: Item) -> Bool {
        if let task = item.task, task.kind == "agent" {
            guard task.status == "running" || task.status == "waiting", task.detail == nil else { return false }
        }
        let text = item.text ?? ""
        return text.hasPrefix("Async agent launched successfully") || text.contains("moved to the background (ID:")
    }

    static func isWake(_ row: ChatRow) -> Bool {
        guard case .notice(let item) = row else { return false }
        return item.kind == .toolResult && item.task?.kind == "agent" && item.wake == true
    }
}

/// Background tasks and the calls that started them: a notice names its call by tool_use_id, or only by the task id
/// the call's result announced ("running in background with ID: …", "Monitor started (task …"). Built with the
/// rows; a call outside the loaded items is simply not found.
nonisolated struct TaskIndex: Equatable, Sendable {
    /// A call's notices, oldest first, by the call's tool_use_id.
    var notes: [String: [TaskNote]] = [:]
    var reports: [String: [Item]] = [:]
    var agentStatuses: [String: String] = [:]
    /// The call a notice came from (notice item id → tool_use_id).
    var calls: [String: String] = [:]
    /// Calls whose result says they went to the background (they may not have reported back yet).
    var started: Set<String> = []
    /// What each of those calls was: its description, and when it started.
    var descriptions: [String: String] = [:]
    var startedAt: [String: Date] = [:]
    /// Every call in the lines, and those whose result is in (`Subagent.running(in:)`).
    var asked: Set<String> = []
    var answered: Set<String> = []

    /// A subagent's id only after "agentId:", as the node reads it: Claude Code 2.1.319's receipt opens with "including the
    /// agentId below", and "below" taken for the id left its notice without its card (#6381).
    nonisolated(unsafe) private static let launched = /(?:(?:running in background with ID|Monitor started \(task|moved to the background \(ID):?|agentId:)\s*([A-Za-z0-9_-]+)/

    static func build(_ items: [Item]) -> TaskIndex {
        var x = TaskIndex()
        var byTask: [String: String] = [:]
        var uses: [String: Item] = [:]
        for it in items {
            switch it.kind {
            case .toolUse:
                if let id = it.toolUseID { uses[id] = it; x.asked.insert(id) }
            case .toolResult:
                if let id = it.toolUseID { x.answered.insert(id) }
                if let id = it.toolUseID, let note = it.task, note.kind == "agent" {
                    x.agentStatuses[id] = note.status ?? ""
                    x.notes[id, default: []].append(note)
                    x.calls[it.id] = id
                    if !SubagentDelivery.isReceipt(it), !(it.text ?? "").isEmpty {
                        x.reports[id, default: []].append(it)
                    }
                    if let task = note.taskID { byTask[task] = id }
                }
                if it.task?.kind == "agent", !SubagentDelivery.isReceipt(it) { continue }
                guard let id = it.toolUseID, let text = it.text, text.contains("background") || text.contains("Monitor started") || text.contains("agentId"),
                      let m = text.firstMatch(of: launched) else { continue }
                // A subagent that ran to its end says its agentId under its report too (to go on with SendMessage):
                // only its launch receipt means it went to the background (#5602: every finished one read as such).
                if let use = uses[id], use.toolName == "Agent" || use.toolName == "Task",
                   !text.contains("Async agent launched"), !text.contains("moved to the background"), use.toolInput?["run_in_background"]?.bool != true {
                    continue
                }
                byTask[String(m.1)] = id
                x.started.insert(id)
                if let use = uses[id] {
                    x.descriptions[id] = use.toolInput?["description"]?.string
                    x.startedAt[id] = use.ts
                }
            case .notice:
                guard let n = it.task, let call = n.toolUseID ?? n.taskID.flatMap({ byTask[$0] }) else { continue }
                x.notes[call, default: []].append(n)
                x.calls[it.id] = call
                if n.kind == "agent", n.status != "event", x.agentStatuses[call] != nil {
                    x.agentStatuses[call] = n.status ?? ""
                }
                if n.kind == "agent", n.status != "event", n.detail?.isEmpty == false {
                    var report = it
                    report.kind = .toolResult
                    report.role = "user"
                    report.toolUseID = call
                    report.text = n.detail
                    report.fullSize = nil
                    report.isError = n.failed || n.status == "error"
                    x.reports[call, default: []].append(report)
                }
                if x.descriptions[call] == nil, let use = uses[call] {
                    x.descriptions[call] = use.toolInput?["description"]?.string
                    x.startedAt[call] = use.ts
                }
            default: break
            }
        }
        return x
    }
}

/// Rows grouped for display: turns, plus standalone rows (recaps, compaction notices) between them.
nonisolated enum ChatBlock: Identifiable, Hashable, Sendable {
    case turn(Turn)
    case row(ChatRow)

    var id: String {
        switch self {
        case .turn(let t): "turn-" + t.id
        case .row(let r): r.id
        }
    }

    static func build(_ rows: [ChatRow]) -> [ChatBlock] {
        var blocks: [ChatBlock] = []
        var current: Turn?

        func close() {
            guard var t = current else { return }
            // The answer is the last thing the assistant said; everything before it is process.
            // (Steps after the final words, rare trailing tool calls, stay in the process.)
            t.steps = t.process
            if let i = t.process.lastIndex(where: { if case .assistant = $0 { true } else { false } }) {
                t.answer = t.process.remove(at: i)
            }
            blocks.append(.turn(t))
            current = nil
        }

        var messageEntry: String?
        // Persists across recap/continuation blocks until the next actual input, not merely until `close`.
        var supervisionRound = false
        for row in rows {
            if let item = row.userInput {
                let sameMessage = current?.ordered.last?.isUserInput == true && item.entry == messageEntry
                let supervision = Injected.of(item)?.isSupervision == true
                if current != nil, sameMessage || (item.queued == true && !supervision && !supervisionRound) {
                    current!.users.append(row)
                    current!.ordered.append(row)
                } else {
                    close()
                    current = Turn(id: row.id, users: [row], ordered: [row])
                }
                if !sameMessage { supervisionRound = supervision }
                messageEntry = item.entry
                continue
            }
            switch row {
            case .recap:
                close()
                blocks.append(.row(row))
            case .backgroundFold:
                close()
                blocks.append(.row(row))
            case .notice(let item):
                // A model switch (#26534) closes the prior exchange so it never folds into the previous turn's work;
                // it draws nothing of its own and marks the next reply (`ModelChanges.markReplyModels`).
                if item.isModelSwitch {
                    close()
                    blocks.append(.row(row))
                } else if item.modelRefusal != nil {
                    // An upstream refusal (#4489): a line of its own after the exchange, never folded into the work row.
                    if current == nil { current = Turn(id: row.id) }
                    current!.trailing.append(row)
                } else if item.wake == true {
                    // A background task woke the idle agent: the turn before it was over, and the last words of that
                    // turn stay its answer. The work it woke is an exchange of its own that opens with the notice,
                    // where a message would be (#9140: kept in the exchange before it, each woken turn's last words
                    // took the answer's place and the real answer folded into the work). After a recap it follows
                    // the recap.
                    close()
                    current = Turn(id: row.id, process: [row], wakes: [item], ordered: [row])
                } else if current == nil {
                    // e.g. a background command finishing after a recap: part of the (next) work, never its own line.
                    current = Turn(id: row.id)
                    current!.process.append(row)
                    current!.ordered.append(row)
                } else if item.task == nil, (item.text ?? "").contains("中断") { // i18n-ignore: matches the hub's notice
                    current!.trailing.append(row)
                } else {
                    current!.process.append(row)
                    current!.ordered.append(row)
                }
            default:
                if current == nil { current = Turn(id: row.id) }
                current!.process.append(row)
                current!.ordered.append(row)
            }
        }
        close()
        return blocks
    }
}

/// One lazily loaded range of a server-side background fold (`fold.scope == "background"`), kept in session memory
/// by `fold.id` and never written to the persistent chat cache.
nonisolated struct ExpandedBackgroundFold: Equatable, Sendable {
    var items: [Item]
    var more: Bool
    var nextFrom: Int?
}

nonisolated enum BackgroundFoldLoadState: Equatable, Sendable {
    case loading
    case failed(String)
    case loaded(ExpandedBackgroundFold)
}

/// Where a batch of items sits in the transcript (the hub's `history` / `from_seq` / `to_seq` / `committed_to_seq`; nil from older hubs).
nonisolated struct ItemSpan: Sendable, Equatable {
    /// The version of the transcript file; another one means it was replaced and its seqs started over.
    var history: String?
    /// The seq the batch continues from (catch-up, live pushes, after_seq pages); nil for pages from the end.
    var from: Int?
    /// The last line the batch accounts for: lines without items count, so it is often past its last item.
    var to: Int?
    /// Stable persisted watermark when a live synthetic projection inflated `to` past durable history; nil means `to` is committed.
    var committedToSeq: Int? = nil
    var clearFloorSeq: Int? = nil
}

nonisolated extension Item {
    /// The transcript entry, shared by all of one input's text and image blocks.
    var entry: String { String(id.prefix { $0 != "#" }) }

    var isUserInput: Bool { role == "user" && (kind == .text || (kind == .image && toolUseID == nil)) }

    /// The block within its transcript line (ids end in "#<n>").
    var part: Int { Self.part(of: id) }

    static func part(of id: String) -> Int {
        guard let hash = id.lastIndex(of: "#") else { return 0 }
        return Int(id[id.index(after: hash)...]) ?? 0
    }

    /// Work a fold may stand for: tool calls, their results and images, thoughts, narration text, work folds. A
    /// server background fold (`scope == "background"`) is a cross-turn summary, never work of one turn.
    var isWork: Bool {
        switch kind {
        case .thinking, .toolUse, .toolResult: true
        case .fold: fold?.isBackground != true
        // Only a fold's range distinguishes narration from a final assistant answer.
        case .text: role == "assistant"
        case .image: toolUseID != nil
        default: false
        }
    }

    var foldStartSeq: Int { fold?.retainedFromSeq ?? seq }
    var foldRequestID: String { "\(foldStartSeq)/\(fold?.throughID ?? "")" }

    /// This fold's range holds `other` (by line, then block).
    func folds(_ other: Item) -> Bool {
        guard let f = fold else { return false }
        return (other.seq, other.part) >= (seq, part) && (other.seq, other.part) <= (f.throughSeq, Self.part(of: f.throughID))
    }
}

nonisolated extension Fold {
    var endPosition: (Int, Int) { (throughSeq, Item.part(of: throughID)) }
}

/// Transcript items and live state of one session, shared by every view showing it.
@Observable
final class ChatStore {
    let key: SessionKey
    @ObservationIgnored private let cacheFolder: URL?
    #if DEBUG
    @ObservationIgnored var initialContinuitySnapshot: NativeContinuitySnapshot?
    @ObservationIgnored var continuityShadowEnabled = true
    #endif
    private(set) var items: [Item] = []
    private(set) var rows: [ChatRow] = []
    private(set) var blocks: [ChatBlock] = []
    /// Every image in the conversation (the viewer pages through them), rebuilt with `blocks`: a view that derived it
    /// from `items` in its body redrew on every item.
    private(set) var images: [ImagePayload] = []
    /// Background tasks and their calls (`TaskIndex`), rebuilt with `blocks`.
    private(set) var tasks = TaskIndex()
    /// Bumped when the items start over (another history, or the latest page replacing what was here): a frozen view
    /// of the old items (`ChatView.Frozen`) means nothing any more.
    private(set) var resets = 0
    /// The latest user text prompt's id, updated when `items` changes so view bodies never scan `items` (P4).
    private(set) var lastPromptID: String?
    /// The latest indexed user input's entry id (matching `EdgeScrubState.marks`), updated when `items` changes.
    private(set) var latestIndexedInputID: String?
    /// True while a history-switch reload is in flight and the previous visible items remain on screen.
    private(set) var isReloadingHistory = false
    /// Bumped whenever `blocks` is rebuilt: views key derived data (the chat's lines) on it instead of diffing blocks.
    @ObservationIgnored private(set) var version = 0
    @ObservationIgnored lazy var directionClear = DirectionClearAction()
    private(set) var clearFloorSeq: Int?
    private(set) var clearGeneration = 0
    @ObservationIgnored private var retiredClearHistory: String?
    @ObservationIgnored private var acceptedClearEpoch: Int?
    private(set) var showingEarlierHistory = false
    private(set) var earlierBefore: Int?
    private(set) var hasMore = false
    private(set) var loadedOnce = false
    /// `blocks` (so the chat's lines) are built from items that include the first backlog. `loadedOnce` turns true as
    /// the backlog merges, before its lines are built (`scheduleRebuild` builds off the main actor): what is looked up
    /// in the lines on screen waits for this one. A cold start with the chat cached gave up on the saved reading place
    /// while the lines were still the cache's last two turns (#597).
    private(set) var backlogBuilt = false
    var screen: String = ""
    /// Text of the assistant message being generated (headless sessions stream it token by token), or what of an
    /// agent's live message its newest items do not hold yet (`agentStreamed`). Set through `showLive`, which a clear's
    /// fallback watches.
    private(set) var liveText: String = ""
    /// Quiet reply indicators observe the start and end of a stream without observing each delta.
    private(set) var hasLiveText = false
    /// The stream of `liveText` is over (a clear came) and it only waits for its transcript line: drawn whole at once,
    /// no longer revealed a few characters a frame (`StreamReveal`, #6651).
    private(set) var liveDone = false
    /// A clear's fallback is tied to this revision. A new delta invalidates it even if the displayed words stay the same.
    @ObservationIgnored private var liveStamp = 0
    /// The newest line when the live text began: its copy is written after it, so lines up to this one are not.
    @ObservationIgnored private var liveSince = 0
    /// The live text is an agent's (its last delta came through `agentStreamed`): a chat of it draws it under the
    /// newest items, as the main chat draws the assistant's, matched against the transcript (`LiveText`).
    private(set) var liveIsAgents = false
    /// An agent's live message as its last delta brought it (docs/integrations/claude-integration.md "Live replies
    /// (MessageDisplay)"), "" for none: never drawn as it is, only what of it the newest items lack (`liveText`).
    @ObservationIgnored private(set) var agentLive = ""
    /// What an agent's live text should be changed while a rebuild was on its way: worked out again when the rebuild
    /// publishes the rows, so words leave the live copy in the same pass their row comes (no gap, no double).
    @ObservationIgnored private var agentLiveDue = false
    /// Where the latest page from the end begins (line, block): what is before it came with older pages, which an
    /// agent's live text is never checked against. Nil: all of it (a cached chat, an older hub's batches).
    @ObservationIgnored private var newestFrom: (Int, Int)?
    /// The accepted transcript item whose row will replace the live copy when the rebuild publishes it.
    @ObservationIgnored private var liveEnds: String?
    var screenStatus: SessionStatus = .unknown
    var screenUpdatedAt: Date?
    var error: String? {
        didSet { if oldValue != error { historyNotFound = false } }
    }
    /// The latest history read answered 404/not_found: its error replaces the first-page loading placeholder.
    var historyNotFound = false
    /// Window metadata published atomically alongside `blocks`, so `ChatView` evaluates feed gating and cutoffs
    /// against the exact transcript generation currently rendered rather than live `items` / `hasMore` mutated ahead
    /// of an asynchronous rebuild.
    nonisolated struct BlocksWindowSnapshot: Equatable, Sendable {
        var history: String?
        var firstSequence: Int?
        var hasItems: Bool = false
        var earliestTimestamp: Date? = nil
        var hasMore: Bool = false
        var loadedOnce: Bool = false
        var anchored: Bool = false
        var partial: Bool = false
    }

    /// True only after an authoritative non-fallback newest tail page or backlog has committed.
    /// Never set by disk cache, degraded fallback snapshots, or single incremental WebSocket pushes.
    private(set) var anchored = false
    /// Session-memory expansion of server background folds keyed by `fold.id` (never written to the chat cache).
    private(set) var backgroundFoldStates: [String: BackgroundFoldLoadState] = [:]
    /// Snapshot of transcript window flags matching the currently published `blocks`.
    private(set) var blocksWindow = BlocksWindowSnapshot()
    /// True when the latest committed page was a degraded fallback snapshot (`fallback == true`).
    private(set) var partial = false
    /// Optional detail line for the pinned `/items` error banner when distinct from the classified headline.
    private(set) var pageError: String?
    /// Classified `/items` load failure shown in the pinned banner while empty or unanchored.
    private(set) var pageErrorKind: ItemsLoadErrorKind?
    /// True while an explicit user-triggered `/items` retry is in flight.
    private(set) var retryingItems = false
    /// True while a bounded automatic `/items` retry timer is pending.
    private(set) var autoRetryPending = false

    /// Whether the pinned `/items` error banner should stay visible above the chat transcript.
    var shouldShowItemsLoadError: Bool {
        pageErrorKind != nil && !historyNotFound && (items.isEmpty || !anchored)
    }

    /// True when an unanchored initial read has settled into an offline/failure or degraded-fallback state with no
    /// automatic retry pending, so available feed cards can render against the fallback or cached window instead of
    /// staying hidden indefinitely.
    var unanchoredFeedSettled: Bool {
        guard !blocksWindow.anchored, !autoRetryPending else { return false }
        return pageErrorKind != nil || historyNotFound || blocksWindow.partial
    }

    private func makeBlocksWindow(
        items: [Item],
        hasMore: Bool,
        loadedOnce: Bool,
        anchored: Bool,
        partial: Bool
    ) -> BlocksWindowSnapshot {
        BlocksWindowSnapshot(
            history: history, firstSequence: items.first?.seq,
            hasItems: !items.isEmpty,
            earliestTimestamp: items.lazy.compactMap(\.ts).first(where: \.isMeaningful),
            hasMore: hasMore,
            loadedOnce: loadedOnce,
            anchored: anchored,
            partial: partial
        )
    }

    func recordItemsLoadError(_ failure: ItemsLoadFailure, historyNotFound: Bool = false) {
        error = failure.summary
        self.historyNotFound = historyNotFound
        retryingItems = false
        if historyNotFound {
            pageError = nil
            pageErrorKind = nil
            autoRetryPending = false
        } else {
            pageError = failure.detail
            pageErrorKind = failure.kind
        }
    }

    func clearItemsLoadError() {
        pageError = nil
        pageErrorKind = nil
        error = nil
        historyNotFound = false
        retryingItems = false
        autoRetryPending = false
    }

    func setRetryingItems(_ retrying: Bool) {
        if retryingItems != retrying { retryingItems = retrying }
    }

    func setAutoRetryPending(_ pending: Bool) {
        if autoRetryPending != pending { autoRetryPending = pending }
    }
    var isLoadingOlder = false
    /// This client's latest send survives replacement of its pending bubble by transcript echo.
    var sendFeedback: ChatSendFeedback?
    /// Messages sent from this phone that the transcript has not shown yet: drawn at the end right away, and a failed one
    /// before the first message written after it (`ChatLines.placeFailed`).
    var pending: [PendingMessage] = [] {
        didSet {
            rebuildQueuePhotoMarks()
            restoreSendFeedbackIfNeeded()
        }
    }
    /// The Persona queue's own messages, kept to derive their photo marks again when the outbox changes.
    @ObservationIgnored private var ownQueue: [String] = []
    /// Local photo counts for the own queue rows, derived once per queue/outbox change rather than in a view body (P4).
    private(set) var queuePhotoMarks: [Int] = []

    func updateQueuePhotoMarks(queued: [String]?, own: Int) {
        ownQueue = Array((queued ?? []).prefix(max(0, own)))
        rebuildQueuePhotoMarks()
    }

    private func rebuildQueuePhotoMarks() {
        let marks = ownQueue.map { raw in
            pending.first { PendingMessage.same($0.text, raw) }?.images.count ?? 0
        }
        if marks != queuePhotoMarks { queuePhotoMarks = marks }
    }
    /// When this phone wrote the messages it sent whose copies have arrived, by their id (`Item.clientMsgID`, upper
    /// case): a failed message goes by the phone's own times, not by when the computer wrote a copy (a queued message
    /// is written when the agent takes it in, minutes later; its clock may differ) (#6023). This run's only.
    @ObservationIgnored private(set) var writtenAt: [String: Date] = [:]
    /// A pending message's real copy arrived and its bubble went (the app saves its outbox).
    @ObservationIgnored var onArrived: (() -> Void)?
    /// Pending messages removed because their transcript copy arrived (for outbox receipt reconciliation, and the app's
    /// record of its own sends, which a withdrawn message is put back from: `AppModel.ownSends`).
    @ObservationIgnored var onArrivedMessages: (([PendingMessage]) -> Void)?
    /// Client message IDs observed on newly added transcript items (even on a successor session after engine switch).
    @ObservationIgnored var onEchoClientMsgIDs: (([String]) -> Void)?
    /// Client message IDs of messages Claude Code took back unanswered (`Item.withdrawn`, #24231), from items that came
    /// in withdrawn or turned withdrawn in this batch. A page read again brings them again: the receiver keeps what it
    /// already handled.
    @ObservationIgnored var onWithdrawn: (([String]) -> Void)?
    /// A queued message taken back out of the agent (Take Back to Edit, Delete) never reaches the transcript. Its sent bubble, hidden
    /// while the queue strip showed it, came back at the end of the chat as if it had gone out again, and stayed while
    /// the agent worked. Drops that bubble: the oldest sent one with those words. Returns whether one went.
    @discardableResult func pulledBack(_ text: String) -> Bool {
        guard let i = pending.firstIndex(where: { $0.state == .sent && PendingMessage.same(text, $0.text) }) else { return false }
        pending.remove(at: i)
        return true
    }
    /// Sent messages whose transcript copy has arrived (gone from `pending`) while the rows with that copy are still
    /// being built: still drawn as they were until those rows are in, the same pass. Dropped at once, the message was
    /// off the screen for a pass, the first one of a new conversation with it (#1911).
    private(set) var arriving: [PendingMessage] = []

    /// Membership and the rebuild that first sees each new or replaced item. A warm pass can
    /// skip unchanged rows using just their IDs, without reading or hashing message bodies.
    @ObservationIgnored private var itemRevisions: [String: Int] = [:]

    private func reindexItems() {
        var next: [String: Int] = [:]
        for item in items { next[item.id] = itemRevisions[item.id] ?? rebuildRevision }
        itemRevisions = next
    }

    func itemsToPrewarm(after revision: Int) -> [Item] {
        items.filter { !$0.isWithdrawn && itemRevisions[$0.id, default: 0] > revision }
    }

    /// The version of the transcript the items come from (`ItemSpan.history`). Another one means the file was replaced
    /// and its seqs started over: everything here is stale.
    @ObservationIgnored private(set) var history: String?
    /// Target history token while a non-destructive history-switch reload (`GET /items`) is in flight.
    @ObservationIgnored private var reloadingHistory: String?
    /// Next expected `from_seq` of a multi-frame `from_seq == 0` replay observed while `reloadingHistory` is in flight.
    @ObservationIgnored private var reloadingPrefixNextFrom: Int?
    /// Active multi-frame `from_seq == 0` replay cursor (`through`: already covered seq, `nextFrom`: expected next chunk).
    @ObservationIgnored private var prefixReplay: (through: Int, nextFrom: Int)?
    /// Everything from the first item through this seq is here, without holes (lines without items count). Catch-ups
    /// ask for what comes after it; 0 = no baseline yet (nothing loaded from the end of the transcript).
    @ObservationIgnored private(set) var covered = 0
    /// Stable persisted watermark when a live synthetic projection inflated `covered` (`to_seq`) past durable history.
    /// Always strictly less than `covered` when present; nil means `covered` itself is committed.
    @ObservationIgnored private(set) var committedToSeq: Int?
    /// End of the last capped page of an incremental re-read that started at or below `committedToSeq`: the next
    /// page continuing from it still re-reads the uncommitted tail.
    @ObservationIgnored private var rereadThrough: Int?
    /// True while `items` contains rows from a degraded `fallback` response that the next authoritative latest page
    /// must replace whole rather than merging by id.
    @ObservationIgnored private(set) var hasFallbackItems = false
    /// Cursor safe for incremental catch-up (`after_seq`) and reconnect (`since_seq`): anchored at `committedToSeq`
    /// while a live synthetic projection exceeds durable history.
    var stableCovered: Int { committedToSeq.map { min($0, covered) } ?? covered }
    /// When the last batch of items came (a push, a page, a pull), empty ones included, or streamed words
    /// (`heardStream`): a subscription that stays quiet while its session moves on has stopped
    /// (`AgentSyncPacing.catchUpAt`). Nil before any.
    @ObservationIgnored private(set) var arrivedAt: Date?
    /// Folds opened here (`unfold`), as far as each reached. A page with one of them again (the latest page can come
    /// twice as a chat opens) leaves its work open: folded again, its row had already fetched it and stayed on
    /// "Loading N steps…" (#6038). Starting over forgets them. By the fold's id, the fold as the page brought it.
    @ObservationIgnored private var opened: [String: Item] = [:]
    /// Detached historical branches returned by `GET /items` (`tail_branches`, #18238) after pure rewinds.
    var tailBranches: [BranchSummary] = []
    /// Known `branch_group` metadata by item ID (#18238). Kept beside `items` so live WebSocket item pushes that
    /// bypass the assistant branch overlay never wipe `‹ 2/2 ›` pills while `items` stays identical to `PersonaCore`.
    private(set) var branchGroupsByItemID: [String: BranchGroup] = [:]
    /// Incremented whenever authoritative branch overlay metadata updates (`branchGroupsByItemID` / `tailBranches`).
    private(set) var branchOverlayVersion: Int = 0

    /// Transcript items with any preserved `branch_group` overlay re-attached for rendering and branch projection.
    var itemsWithBranchGroups: [Item] {
        guard !branchGroupsByItemID.isEmpty else { return items }
        return items.map { item in
            guard item.branchGroup == nil, let preserved = branchGroupsByItemID[item.id] else { return item }
            var copy = item
            copy.branchGroup = preserved
            return copy
        }
    }

    /// Applies authoritative branch overlay metadata from a full `GET /items` page without resetting the list.
    func applyBranchOverlay(items pageItems: [Item], tailBranches: [BranchSummary]?) {
        var changed = false
        for item in pageItems {
            if let group = item.branchGroup {
                if branchGroupsByItemID[item.id] != group {
                    branchGroupsByItemID[item.id] = group
                    changed = true
                }
            } else if branchGroupsByItemID[item.id] != nil {
                branchGroupsByItemID.removeValue(forKey: item.id)
                changed = true
            }
        }
        let nextTail = tailBranches ?? []
        if self.tailBranches != nextTail {
            self.tailBranches = nextTail
            changed = true
        }
        if changed { branchOverlayVersion &+= 1 }
    }

    /// Updates `tailBranches` from an incremental `/items` or WebSocket batch.
    func applyTailBranches(_ branches: [BranchSummary]?, authoritative: Bool) {
        guard let branches else {
            if authoritative && !tailBranches.isEmpty {
                tailBranches = []
                branchOverlayVersion &+= 1
            }
            return
        }
        if tailBranches != branches {
            tailBranches = branches
            branchOverlayVersion &+= 1
        }
    }

    init(key: SessionKey, cacheFolder: URL? = nil) {
        self.key = key
        self.cacheFolder = cacheFolder
        // Paint the last exchanges from the disk cache right away; the server's backlog merges in after.
        if let cached = ChatCache.load(key, in: cacheFolder) {
            clearFloorSeq = cached.clearFloorSeq
            // Refs again: a cache written before they named a chat's group of hubs (#1555) sent its pictures to the
            // current group's hub.
            items = Self.withImageRefs(cached.items, key)
            reindexItems()
            for it in items {
                if let bg = it.branchGroup { branchGroupsByItemID[it.id] = bg }
            }
            hasMore = cached.hasMore
            history = cached.history
            covered = cached.covered ?? (cached.items.last?.seq ?? 0)
            rows = ChatStore.buildRows(items)
            blocks = ChatBlock.build(rows)
            blocksWindow = makeBlocksWindow(items: items, hasMore: hasMore, loadedOnce: loadedOnce, anchored: anchored, partial: partial)
            tasks = TaskIndex.build(items)
            syncPromptMarkers()
            version += 1
        }
    }

    var lastSeq: Int { items.last?.seq ?? 0 }

    /// Streamed words came for the chat: its subscription is alive while a long reply is written, though no batch
    /// comes until it ends.
    func heardStream() { arrivedAt = .now }
    /// The time of the newest line that has one (nil: none has); a folded run counts as its last step.
    var newestLineAt: Date? { items.last(where: { $0.ts != nil }).flatMap { $0.fold?.until ?? $0.ts } }

    /// What a batch left to do: nothing, fetch what comes after `covered` (a hole, or a catch-up the hub capped), or
    /// start over from the latest page (the transcript was replaced under a continuing batch).
    enum Gap: Equatable { case none, fill, reload }

    /// Takes a batch of items with its place in the transcript. Batches that continue from a seq must start inside
    /// what is here (`span.from <= covered`) — one that does not reveals a hole, which `fill` fetches; its items are
    /// kept meanwhile. A page counted back from the end that does not reach what is here replaces it (an old disk
    /// cache, several exchanges behind). Without a span (an older hub) batches are trusted, as before.
    @discardableResult
    func apply(_ new: [Item], span: ItemSpan, backlog: Bool = false, hasMore: Bool? = nil, moreAfter: Bool = false,
               fallback: Bool = false, authoritativeTail: Bool? = nil, batchMore: Bool = false) -> Gap {
        let kind: NativeContinuityInput.Kind = (authoritativeTail ?? (backlog && span.from == nil)) ? .latest : .pushed
        return apply(.batch(kind, items: new, span: span,
                            backlog: backlog, hasMore: hasMore, moreAfter: moreAfter,
                            fallback: fallback, batchMore: batchMore)) ?? .none
    }

    /// Clears an in-flight history-switch reload marker when the replacement HTTP read could not complete.
    func clearPendingReload() {
        reloadingHistory = nil
        reloadingPrefixNextFrom = nil
        if isReloadingHistory { isReloadingHistory = false }
    }

    private func syncPromptMarkers() {
        // A withdrawn message is not drawn (`buildRows`): neither marker stands on it.
        let promptID = items.last { $0.role == "user" && $0.kind == .text && !$0.isWithdrawn }?.id
        if lastPromptID != promptID { lastPromptID = promptID }
        let indexedID = items.last { item in
            item.isUserInput &&
            !item.isWithdrawn &&
            Injected.of(item) == nil &&
            item.from == nil &&
            MessageSource.of(item) == nil &&
            !(item.text ?? "").hasPrefix("/loop")
        }?.entry
        if latestIndexedInputID != indexedID { latestIndexedInputID = indexedID }
    }

    /// True when a history-change `from_seq == 0` push looks like a partial or multi-frame replay of a long
    /// transcript rather than a tiny self-contained rewrite (e.g. `new_history_from_zero_is_self_contained`).
    private func shouldReloadHistoryFromZero(new: [Item], backlog: Bool, hasMore: Bool?, moreAfter: Bool) -> Bool {
        guard !items.isEmpty else { return false }
        if backlog || hasMore == true || moreAfter { return true }
        if self.hasMore, (items.first?.seq ?? 0) > 1 { return true }
        return !self.hasMore && (items.count > 20 || new.count > 20)
    }

    /// True when a history-change `from_seq > 0` push is a lightweight tip-reset (`items: []`, as emitted by
    /// `#18351`, `#20864`, and `logicalRebind`) rather than a destructive continuation carrying new-history items.
    private func isLightweightTipReset(new: [Item], span: ItemSpan) -> Bool {
        new.isEmpty && (span.from ?? 0) > 0
    }

    func acceptsClearReceipt(epoch: Int) -> Bool {
        guard epoch > (acceptedClearEpoch ?? 0) else { return false }
        acceptedClearEpoch = epoch
        return true
    }

    nonisolated static func restoreReadingLine(history: String?, savedHistory: String?, line: String?) -> String? {
        guard let history, history == savedHistory else { return nil }
        return line
    }

    /// Drop responses from the previous generation even if their async read began before the clear committed.
    func acceptsClearBoundary(_ span: ItemSpan) -> Bool {
        guard let clearFloorSeq else { return true }
        guard let floor = span.clearFloorSeq, let incoming = span.history else { return false }
        return floor >= clearFloorSeq && incoming != retiredClearHistory
    }

    func adoptableClearChange(_ span: ItemSpan) -> Bool {
        guard let floor = span.clearFloorSeq, floor >= 0, let incoming = span.history, !incoming.isEmpty else { return false }
        return acceptsClearBoundary(span) && (clearFloorSeq != floor || history != incoming)
    }

    @discardableResult
    func adoptClearBoundary(_ span: ItemSpan) -> Bool {
        guard adoptableClearChange(span), let floor = span.clearFloorSeq, let incoming = span.history else { return false }
        if history != incoming { retiredClearHistory = history }
        reset()
        clearFloorSeq = floor
        history = incoming
        covered = floor
        clearGeneration += 1
        awaitsCacheBaseline = false
        showingEarlierHistory = false
        earlierBefore = nil
        // Old rows and streaming text must leave in this pass, ahead of the asynchronous rebuild.
        rows = []
        blocks = []
        blocksWindow = BlocksWindowSnapshot()
        images = []
        tasks = TaskIndex()
        dropLive()
        sendFeedback = nil
        cacheSaver.cancel()
        if keepsCache {
            ChatCache.queueSave(key, items: [], hasMore: false, history: incoming, covered: floor,
                                clearFloorSeq: floor, in: cacheFolder)
        }
        return true
    }

    /// A direction can have earlier cards even when there are no earlier transcript lines.
    func revealEarlierHistoryWithoutItems() {
        showingEarlierHistory = true
    }

    /// Older pages have a separate cursor. Neither the subscription nor the default cache resumes from this window.
    func appendEarlierHistory(_ page: APIClient.ItemsResponse, requestedBefore: Int) {
        guard let floor = clearFloorSeq, page.clearFloorSeq == floor, page.history == history else { return }
        showingEarlierHistory = true
        let next = page.fromSeq.map { $0 + 1 } ?? page.items.first?.seq
        earlierBefore = page.hasMore ? next.flatMap { $0 < requestedBefore ? $0 : nil } : nil
        mergeNative(page.items.filter { $0.seq <= floor })
    }

    func hideEarlierHistory() {
        guard showingEarlierHistory, let floor = clearFloorSeq else { return }
        showingEarlierHistory = false
        earlierBefore = nil
        let removed = Set(items.lazy.filter { $0.seq <= floor }.map(\.id))
        items.removeAll { $0.seq <= floor }
        for id in removed {
            itemRevisions[id] = nil
            branchGroupsByItemID[id] = nil
        }
        opened = opened.filter { $0.value.seq > floor }
        invalidateSettled()
        syncPromptMarkers()
        scheduleRebuild()
    }

    private func updateCommitted(_ committed: Int?, authoritativeTail: Bool, replacedThrough: Int? = nil) {
        if let committed {
            let effective: Int
            if authoritativeTail {
                effective = committed
            } else if let existing = committedToSeq {
                // While an uncommitted tail is active, non-authoritative batches cannot advance the local watermark
                // past what this batch actually re-read and replaced, or unreplaced projections would be persisted
                // and skipped by later catch-up requests.
                effective = min(committed, max(existing, replacedThrough ?? existing))
            } else {
                effective = committed
            }
            committedToSeq = (effective >= 0 && effective < covered) ? effective : nil
        } else if authoritativeTail {
            committedToSeq = nil
        } else if let existing = committedToSeq, existing >= covered {
            committedToSeq = nil
        }
        if committedToSeq == nil { rereadThrough = nil }
    }

    nonisolated private struct PriorUserSlot: Hashable, Sendable {
        let seq: Int
        let part: Int
    }

    private static func matchesPriorUserText(_ priorText: String, _ item: Item) -> Bool {
        if item.fullSize != nil {
            let start = PendingMessage.normalize(item.cutText)
            let prior = PendingMessage.normalize(priorText)
            if start.count >= 8 && prior.hasPrefix(start) { return true }
        }
        return PendingMessage.same(priorText, item.text ?? "")
    }

    private func hasCrossWatermarkVisibleFoldUncoveredBy(from: Int, committedFloor: Int) -> Bool {
        items.contains { item in
            guard item.fold != nil else { return false }
            let itemStart = min(item.seq, item.foldStartSeq)
            let itemEnd = max(item.seq, item.fold?.throughSeq ?? item.seq)
            return itemStart <= from && itemEnd > committedFloor
        }
    }

    private struct DroppedUncommitted {
        var itemsByID: [String: Item] = [:]
        var openedFolds: [Item] = []
    }

    @discardableResult
    private func dropUncommittedTail(above committedFloor: Int, through upperInclusive: Int?) -> DroppedUncommitted {
        var removed: [String: Item] = [:]
        for item in items {
            let itemStart = min(item.seq, item.foldStartSeq)
            let itemEnd = max(item.seq, item.fold?.throughSeq ?? item.seq)
            if itemEnd > committedFloor && (upperInclusive.map { itemStart <= $0 } ?? true) {
                removed[item.id] = item
            }
        }
        var removedOpened: [Item] = []
        opened = opened.filter { _, fold in
            let foldStart = min(fold.seq, fold.foldStartSeq)
            let foldEnd = max(fold.seq, fold.fold?.throughSeq ?? fold.seq)
            let remove = foldEnd > committedFloor && (upperInclusive.map { foldStart <= $0 } ?? true)
            if remove { removedOpened.append(fold) }
            return !remove
        }
        guard !removed.isEmpty else { return DroppedUncommitted(itemsByID: [:], openedFolds: removedOpened) }
        items.removeAll { removed[$0.id] != nil }
        for id in removed.keys {
            itemRevisions[id] = nil
            branchGroupsByItemID[id] = nil
            backgroundFoldStates[id] = nil
        }
        invalidateSettled()
        return DroppedUncommitted(itemsByID: removed, openedFolds: removedOpened)
    }

    /// The native implementation behind the shared adapter. Its result is the only production result.
    func applyNative(_ new: [Item], span: ItemSpan, backlog: Bool = false, hasMore: Bool? = nil, moreAfter: Bool = false,
                     fallback: Bool = false, authoritativeTail: Bool = false, batchMore: Bool = false) -> Gap {
        guard acceptsClearBoundary(span) else { return .none }
        adoptClearBoundary(span)
        let new = new.publicRefusals()
        if let floor = span.clearFloorSeq, let to = span.to, to == floor,
           covered > to, new.isEmpty { return .none }
        arrivedAt = .now
        if fallback { cacheSaver.cancel() }
        let before = (history, covered, committedToSeq, self.hasMore, awaitsCacheBaseline)
        defer {
            if !fallback, before != (history, covered, committedToSeq, self.hasMore, awaitsCacheBaseline) { scheduleSave() }
            newestArrived()
        }
        if let pending = reloadingHistory {
            if let h = span.history, h != pending {
                // Another history change arrived before the reload finished; re-target below.
                clearPendingReload()
            } else if span.history == pending, span.from == nil, !moreAfter, hasMore != nil || backlog {
                let nextFrom = reloadingPrefixNextFrom
                clearPendingReload()
                replaceNative(with: new, hasMore: hasMore ?? true, span: span, fallback: fallback)
                if backlog && !fallback { loadedOnce = true }
                let replayThrough = stableCovered
                if self.hasMore, let nextFrom, nextFrom < replayThrough {
                    prefixReplay = (through: replayThrough, nextFrom: nextFrom)
                }
                return .none
            } else {
                // Keep the previous visible page intact while GET /items is in flight, track contiguous
                // prefix replay progress, and ignore early or untagged replay chunks.
                if span.history == pending, let from = span.from, let to = span.to, to > from {
                    if from == 0 || from == reloadingPrefixNextFrom {
                        reloadingPrefixNextFrom = to
                    }
                }
                return .none
            }
        }
        if let h = span.history, let mine = history, h != mine {
            let reloadFromZero = span.from == 0 && shouldReloadHistoryFromZero(new: new, backlog: backlog, hasMore: hasMore, moreAfter: moreAfter || batchMore)
            if reloadFromZero || isLightweightTipReset(new: new, span: span) {
                flushCache()
                awaitsCacheBaseline = true
                cacheSaver.cancel()
                reloadingHistory = h
                reloadingPrefixNextFrom = reloadFromZero ? span.to : nil
                if !isReloadingHistory { isReloadingHistory = true }
                return .reload
            }
            let needsReload = (span.from ?? 0) > 0
            if needsReload { flushCache() } // submit any valid old snapshot before clearing the store
            reset()
            history = h
            awaitsCacheBaseline = needsReload || fallback
            if awaitsCacheBaseline { cacheSaver.cancel() }
            if needsReload { return .reload }
        }
        if let floor = span.clearFloorSeq, !loadedOnce, !backlog,
           span.from == floor, span.to == floor, new.isEmpty {
            if !fallback {
                anchored = true
                partial = false
                clearItemsLoadError()
                loadedOnce = true
            }
            scheduleRebuild()
        }
        if !fallback, span.from == 0 || (span.from == nil && (backlog || span.to != nil)) { awaitsCacheBaseline = false }
        if let h = span.history { history = h }
        let endOfStream = !moreAfter && !batchMore
        guard let to = span.to else {
            if span.from == nil, authoritativeTail, !fallback, endOfStream, hasFallbackItems || (partial && !anchored) {
                replaceNative(with: new, hasMore: hasMore ?? true, span: span, fallback: false)
                if backlog { loadedOnce = true }
                return .none
            }
            mergeNative(new, backlog: backlog, hasMore: hasMore, fallback: fallback, authoritative: backlog)
            // Never jump covered from 0 on an unanchored incremental push or degraded fallback page.
            if !fallback && (anchored || backlog || covered > 0) {
                covered = max(covered, lastSeq)
            }
            if !fallback {
                updateCommitted(span.committedToSeq, authoritativeTail: authoritativeTail)
            }
            return moreAfter ? .reload : .none
        }
        if let from = span.from, !(backlog && hasMore != nil && span.clearFloorSeq != nil) {
            func shouldReloadShrunkReplay(fromActivePrefixReplay: Bool) -> Bool {
                guard !fallback, endOfStream, let prevCommitted = committedToSeq, to < covered else { return false }
                return from <= prevCommitted || rereadThrough == from || fromActivePrefixReplay
            }
            var incoming = new
            var trimmedPrefixReplay = false
            var effectiveFrom = from
            if let firstSeq = items.first?.seq {
                let rawMin = new.map(\.seq).min()
                let rawMax = new.map(\.seq).max()
                let throughBase = stableCovered
                if !backlog, from == 0 {
                    if let rawMin, rawMin < firstSeq, throughBase > 0 {
                        prefixReplay = (through: throughBase, nextFrom: 0)
                    } else {
                        prefixReplay = nil
                    }
                }
                if let active = prefixReplay, from == active.nextFrom {
                    let cutoff = min(active.through, stableCovered)
                    let tail = new.filter { $0.seq > cutoff }
                    if to > from, to < cutoff {
                        prefixReplay = (through: cutoff, nextFrom: to)
                    } else {
                        prefixReplay = nil
                    }
                    if tail.isEmpty, to <= cutoff {
                        if shouldReloadShrunkReplay(fromActivePrefixReplay: true) { return .reload }
                        return moreAfter && to >= stableCovered ? .fill : .none
                    }
                    incoming = tail
                    trimmedPrefixReplay = true
                    effectiveFrom = max(from, cutoff)
                } else if self.hasMore {
                    let frameEnd = rawMax ?? to
                    // While older history is unloaded (hasMore == true), ignore gapped early replay chunks
                    // that end strictly before the loaded window so they cannot create holes or drag timestamps back.
                    if frameEnd < firstSeq {
                        if shouldReloadShrunkReplay(fromActivePrefixReplay: false) { return .reload }
                        if throughBase > 0, to < throughBase {
                            prefixReplay = (through: throughBase, nextFrom: to)
                        }
                        return .none
                    }
                    if let rawMin, rawMin < firstSeq {
                        let cutoff = from < firstSeq && throughBase > 0 ? throughBase : (firstSeq - 1)
                        let tail = new.filter { $0.seq > cutoff }
                        if throughBase > 0, to < throughBase {
                            prefixReplay = (through: throughBase, nextFrom: to)
                        }
                        if tail.isEmpty, to <= cutoff {
                            if shouldReloadShrunkReplay(fromActivePrefixReplay: false) { return .reload }
                            return moreAfter && to >= stableCovered ? .fill : .none
                        }
                        incoming = tail
                        trimmedPrefixReplay = true
                        effectiveFrom = max(from, cutoff)
                    }
                }
            }
            // An incremental read anchored at or before an uncommitted synthetic watermark (or continuing such a
            // capped or multi-frame re-read page by page) whose complete answer ends below the inflated `covered`
            // means the live tail shrank on persistence: reload cleanly to drop obsolete synthetic steps and refresh
            // `committedToSeq`.
            if !fallback, let prevCommitted = committedToSeq,
               (from <= prevCommitted || rereadThrough == from),
               endOfStream, to < covered {
                return .reload
            }
            // A read that starts at or below the uncommitted watermark (or continues such a read page by page) is the
            // complete answer for `(from, to]`. Synthetic items in that range that it no longer carries were replaced
            // on persistence, often by the same line under a new id: drop them before merging by id, or the old
            // projection stays beside the persisted copy.
            let inRereadWindow = !fallback && committedToSeq.map { from <= $0 || rereadThrough == from } == true
            let reread: Int? = (inRereadWindow && (!incoming.isEmpty || (trimmedPrefixReplay && !new.isEmpty)))
                ? committedToSeq
                : nil
            if let prevCommitted = reread, hasCrossWatermarkVisibleFoldUncoveredBy(from: effectiveFrom, committedFloor: prevCommitted) {
                return .reload
            }
            let dropped = reread.map { dropUncommittedTail(above: max($0, from), through: to) } ?? DroppedUncommitted()
            // A continuation from line 0 with endOfStream covers the entire transcript; any mid-stream push (`from > 0`)
            // while unanchored is strictly incremental and must neither clear `pageError` nor jump `covered`.
            let authoritativeSpan = !fallback && (
                trimmedPrefixReplay
                    ? (backlog && endOfStream)
                    : ((backlog && endOfStream && (from == 0 || covered > 0)) || (from == 0 && endOfStream && covered == 0))
            )
            mergeNative(incoming, backlog: backlog, hasMore: hasMore, fallback: fallback,
                        authoritative: authoritativeSpan, replacedByID: dropped.itemsByID,
                        replacedOpenedFolds: dropped.openedFolds)
            // No baseline yet: the backlog from the end sets one. A batch from line 0 (a new session watched from its
            // first line) is its own baseline: without it, holes after it went unnoticed. If the backlog already came
            // and set none (the transcript did not exist yet) and the first lines' push was lost, only the latest
            // page tells where we are.
            if covered == 0 && from > 0 { return loadedOnce ? .reload : .none }
            guard from <= covered else { return .fill }
            if !fallback {
                covered = max(covered, to)
                if reread != nil || inRereadWindow {
                    rereadThrough = (moreAfter || batchMore) ? to : nil
                }
                // A complete re-read reaching the tip settles the watermark: what it says about `committed_to_seq`
                // (including saying nothing, which means the tail is persisted) replaces the old one. Intermediate
                // `batch_more` frames may split multi-block lines across adjacent frames, so never advance the safe
                // watermark past the pre-batch frontier until `!batchMore` arrives.
                let settles = reread != nil && endOfStream && to >= covered
                updateCommitted(span.committedToSeq, authoritativeTail: authoritativeTail || settles,
                                replacedThrough: (reread != nil && !batchMore) ? to : nil)
            }
            return moreAfter ? .fill : .none
        }
        // A page from the end.
        if let first = new.first { newestFrom = (first.seq, first.part) }
        if (covered > 0 && new.first.map({ $0.seq > covered + 1 }) == true)
            || (authoritativeTail && !fallback && (hasFallbackItems || (partial && !anchored))) {
            replaceNative(with: new, hasMore: hasMore ?? true, span: span, fallback: fallback)
            if backlog && !fallback { loadedOnce = true }
            return .none
        }
        // If an authoritative latest page arrives after an uncommitted synthetic projection, drop the obsolete
        // synthetic tail above the prior committed watermark before merging (or replace when the page no longer
        // overlaps the committed prefix or cannot cover an existing cross-watermark visible fold).
        if authoritativeTail, !fallback, let prevCommitted = committedToSeq {
            let uncoveredFold = new.first.map {
                hasCrossWatermarkVisibleFoldUncoveredBy(from: $0.seq - 1, committedFloor: prevCommitted)
            } ?? false
            let disjoint = to < prevCommitted
                || (new.first.map { $0.seq > prevCommitted + 1 } ?? false)
                || uncoveredFold
            if disjoint {
                replaceNative(with: new, hasMore: hasMore ?? true, span: span, fallback: fallback)
                if backlog && !fallback { loadedOnce = true }
                return .none
            }
            let shrank = to < covered
            let dropped = (!new.isEmpty || to <= prevCommitted)
                ? dropUncommittedTail(above: prevCommitted, through: shrank ? nil : to)
                : DroppedUncommitted()
            mergeNative(new, backlog: backlog, hasMore: hasMore, fallback: fallback,
                        authoritative: true, replacedByID: dropped.itemsByID,
                        replacedOpenedFolds: dropped.openedFolds)
            covered = shrank ? to : max(covered, to)
            updateCommitted(span.committedToSeq, authoritativeTail: true)
            return .none
        }
        mergeNative(new, backlog: backlog, hasMore: hasMore, fallback: fallback, authoritative: true)
        if !fallback {
            covered = max(covered, to)
            updateCommitted(span.committedToSeq, authoritativeTail: authoritativeTail)
        }
        return .none
    }

    private func reset() {
        clearPendingReload()
        prefixReplay = nil
        resets += 1
        invalidateSettled()
        items = []
        itemRevisions = [:]
        opened = [:]
        branchGroupsByItemID = [:]
        tailBranches = []
        newestFrom = nil
        liveSince = 0 // the new file's seqs started over
        covered = 0
        committedToSeq = nil
        rereadThrough = nil
        hasFallbackItems = false
        hasMore = false
        loadedOnce = false
        backlogBuilt = false
        anchored = false
        blocksWindow = BlocksWindowSnapshot()
        partial = false
        historyNotFound = false
        backgroundFoldStates = [:]
        syncPromptMarkers()
        scheduleRebuild()
    }

    func merge(_ new: [Item], backlog: Bool = false, hasMore: Bool? = nil, fallback: Bool = false, authoritative: Bool? = nil) {
        // Legacy merges keep the native reducer and the shadow's previous snapshot in lockstep. Production adapter
        // inputs arrive through applyNative; this path only prevents direct native callers from creating a stale base.
        #if DEBUG
        updateContinuitySnapshotForNativeMutation()
        #endif
        mergeNative(new, backlog: backlog, hasMore: hasMore, fallback: fallback, authoritative: authoritative)
        #if DEBUG
        updateContinuitySnapshotForNativeMutation()
        #endif
    }

    private func mergeNative(_ new: [Item], backlog: Bool = false, hasMore: Bool? = nil, fallback: Bool = false,
                             authoritative: Bool? = nil, publishUnchangedWindow: Bool = true,
                             replacedByID: [String: Item] = [:], replacedOpenedFolds: [Item] = []) {
        let new = new.publicRefusals()
        let commitsAuthoritative = !fallback && (authoritative ?? backlog)
        if commitsAuthoritative {
            anchored = true
            partial = false
            clearItemsLoadError()
        } else if fallback {
            partial = true
            if !new.isEmpty { hasFallbackItems = true }
            cacheSaver.cancel()
        } else if anchored, !new.isEmpty {
            // An incremental push on an already-anchored session clears any transient inline error; while unanchored,
            // a single incremental push must never clear `pageError` or mark the session anchored.
            error = nil
            historyNotFound = false
        }
        // A replayed disk cache can hold an id twice. Keep the newest copy before indexing, but only after collecting
        // promotion evidence; the index has unique keys, so a count mismatch finds this without scanning every ordinary merge.
        func newestCopies(_ list: [Item]) -> [Item] {
            guard list.count > 1 else { return list }
            var seen = Set<String>()
            return Array(list.reversed().filter { seen.insert($0.id).inserted }.reversed())
        }
        let deduplicated = items.count != itemRevisions.count
        // Promotion is monotone, including when deduplication or overlapping real work takes a promoted fold's place.
        // Retain it on the replacement items before either kind of overlap removes evidence. Opened folds count too: a repeated
        // folded page can bring authoritative promotion while the UI keeps that work expanded.
        let evidence = (items + Array(opened.values) + Array(replacedByID.values) + replacedOpenedFolds + new)
            .filter { $0.supervisionUser == true || $0.fold?.supervisionUser == true }
        let promotedIDs = Set(evidence.filter { $0.supervisionUser == true }.map(\.id))
        let promotedFolds = evidence.filter { $0.fold != nil }
        let promotedWork = evidence.filter(\.isWork)
        func retainingPromotion(_ list: [Item]) -> [Item] {
            guard !evidence.isEmpty else { return list }
            return list.map { it in
                guard promotedIDs.contains(it.id) ||
                    (it.isWork && promotedFolds.contains { $0.folds(it) }) ||
                    (it.fold != nil && promotedWork.contains { it.folds($0) }) else { return it }
                var it = it
                it.supervisionUser = true
                if it.fold != nil { it.fold?.supervisionUser = true }
                return it
            }
        }
        if deduplicated {
            items = newestCopies(items)
            reindexItems()
        }
        let retained = retainingPromotion(items)
        var changed = !replacedByID.isEmpty || deduplicated || retained != items
        if changed { items = retained; invalidateSettled() }
        var promoted = newestCopies(retainingPromotion(new))
        let incomingFolds = promoted.filter { $0.fold != nil && $0.fold?.isBackground != true }
        if !incomingFolds.isEmpty {
            let folds = items.filter { $0.fold != nil && $0.fold?.isBackground != true } + incomingFolds
            let plans = folds.filter { $0.fold?.planSnapshot != nil }
            if !plans.isEmpty {
                func merged(_ item: Item) -> Item? {
                    guard let fold = item.fold else { return item }
                    if plans.contains(where: { Self.earlierFold(item, overlaps: $0) }) { return nil }
                    let matching = plans.filter { $0.fold?.throughID == fold.throughID }
                        .min { $0.foldStartSeq < $1.foldStartSeq }
                    guard let snapshot = fold.planSnapshot ?? matching?.fold?.planSnapshot else { return item }
                    var retained = fold
                    retained.planSnapshot = snapshot
                    let starts = folds.lazy.filter { Self.earlierFold($0, overlaps: item) }.map(\.foldStartSeq)
                    let first = min(starts.min() ?? item.foldStartSeq, matching?.foldStartSeq ?? item.foldStartSeq, item.foldStartSeq)
                    retained.retainedFromSeq = first < item.seq ? first : nil
                    var merged = item
                    merged.fold = retained
                    return merged
                }
                let existing = items.compactMap(merged)
                if existing != items {
                    items = existing
                    reindexItems()
                    invalidateSettled()
                    changed = true
                }
                promoted = promoted.compactMap(merged)
            }
        }
        let batchWork = promoted.filter { $0.isWork && $0.kind != .fold }
        // A partial overlap cannot replace the last plan in a fold. Keep the fold (and its open action) until its
        // complete work arrives. A complete range fetched by unfoldNative removes the fold before merging it.
        let retainedPlanFolds = partialPlanFolds(in: items, incoming: promoted, overlappedBy: batchWork)
        let fresh = promoted.filter { it in
            guard !stillOpen(it) else { return false }
            if it.kind == .fold {
                if it.fold?.isBackground == true { return true }
                return retainedPlanFolds.contains(where: { $0.id == it.id }) || !batchWork.contains { it.folds($0) }
            }
            return !it.isWork || !retainedPlanFolds.contains { $0.folds(it) }
        }
        if dropFolded(by: fresh) { changed = true }
        if dropOverlappingFolds(by: fresh) { changed = true }
        // Pages can repeat an id with new metadata or a completed receipt. The new copy wins, but never erases the
        // evidence above. Append-only pushes keep the fast path without building an index.
        let indices = fresh.contains { itemRevisions[$0.id] != nil } ? Dictionary(uniqueKeysWithValues: items.enumerated().map { ($0.element.id, $0.offset) }) : [:]
        var inOrder = !deduplicated // Keeping the last cached copies can move an older line behind a newer one.
        var added: [Item] = []
        var withdrawn: [String] = [] // client ids of messages withdrawn in this batch (#24231)
        for it in Self.withImageRefs(fresh, key) {
            if let group = it.branchGroup, branchGroupsByItemID[it.id] != group {
                branchGroupsByItemID[it.id] = group
                branchOverlayVersion &+= 1
            }
            if let i = indices[it.id] {
                if items[i] != it {
                    if (items[i].seq, items[i].part) != (it.seq, it.part) { inOrder = false }
                    if it.isWithdrawn, !items[i].isWithdrawn, let id = it.clientMsgID { withdrawn.append(id) }
                    items[i] = it
                    itemRevisions[it.id] = rebuildRevision + 1
                    invalidateSettled()
                    changed = true
                }
                continue
            }
            guard itemRevisions[it.id] == nil else { continue }
            if let last = items.last, (it.seq, it.part) < (last.seq, last.part) { inOrder = false }
            itemRevisions[it.id] = rebuildRevision + 1
            items.append(it)
            if let previous = replacedByID[it.id] {
                // Re-read retained or updated an item already shown under the same id: treat it as an in-place
                // replacement rather than a newly arrived line so pending-message text fallback cannot consume a
                // newer message with matching text.
                if it.isWithdrawn, !previous.isWithdrawn, let id = it.clientMsgID { withdrawn.append(id) }
            } else {
                added.append(it)
                if it.isWithdrawn, let id = it.clientMsgID { withdrawn.append(id) }
            }
            changed = true
        }
        // One message's words and pictures carry the same id: once each.
        if withdrawn.count > 1 {
            var seen = Set<String>()
            withdrawn = withdrawn.filter { seen.insert($0.uppercased()).inserted }
        }
        // "Nothing older" only counts from a page that reaches our oldest item: a catch-up batch (newer items only)
        // saying so had the list stop at its oldest loaded message with no way further up.
        let reachesStart = new.map(\.seq).min().map { $0 <= (items.first?.seq ?? .max) } ?? false
        if let hasMore, backlog, !loadedOnce || items.count <= new.count, hasMore || reachesStart {
            if fallback {
                // Never lock upward paging on a degraded fallback snapshot.
                self.hasMore = self.hasMore || hasMore
            } else {
                self.hasMore = hasMore
            }
        }
        if backlog && !fallback { loadedOnce = true }
        guard changed else {
            if backlog, !fallback, !rebuildScheduled, !backlogBuilt { backlogBuilt = true } // nothing new: the built lines have it all
            if publishUnchangedWindow, !rebuildScheduled {
                blocksWindow = makeBlocksWindow(
                    items: self.items,
                    hasMore: self.hasMore,
                    loadedOnce: self.loadedOnce,
                    anchored: self.anchored,
                    partial: self.partial
                )
            }
            return
        }
        if !pending.isEmpty { // the real message arrived: drop the local copy, one per message
            let before = pending.count
            var arrived: [PendingMessage] = []
            let priorUserTextsBySlot: [PriorUserSlot: [String]] = replacedByID.isEmpty ? [:] :
                Dictionary(grouping: replacedByID.values.filter {
                    $0.role == "user" && $0.kind == .text && Injected.of($0) == nil && MessageSource.of($0) == nil
                }) { PriorUserSlot(seq: $0.seq, part: $0.part) }
                    .mapValues { $0.compactMap(\.text) }
            for it in added {
                // If an already-shown user message without `client_msg_id` was replaced under a new id at the same
                // `(seq, part)` (live-to-disk switch or same-generation page replace), do not let text fallback
                // consume a newer pending bubble carrying the same words.
                if it.clientMsgID == nil,
                   it.role == "user", it.kind == .text,
                   Injected.of(it) == nil, MessageSource.of(it) == nil,
                   let priorTexts = priorUserTextsBySlot[PriorUserSlot(seq: it.seq, part: it.part)],
                   priorTexts.contains(where: { Self.matchesPriorUserText($0, it) }) {
                    continue
                }
                if let i = pending.firstIndex(where: { PendingMessage.arrived($0, as: it) }) {
                    let p = pending.remove(at: i)
                    arrived.append(p)
                    if sendFeedback?.id == p.id { sendFeedback?.echo(sequence: it.seq) }
                    if let at = p.createdAt {
                        if writtenAt.count >= 500 { writtenAt = writtenAt.filter { $0.value > at.addingTimeInterval(-86400) } }
                        writtenAt[p.id.uuidString] = at
                    }
                    // A copy that came in withdrawn never gets a row: drawn while the rows are built, it flashed.
                    if !it.isWithdrawn { arriving.append(p) }
                }
            }
            // A withdrawn message is settled too, whichever way its copy came (#24231): never left Sending or turned
            // into a failed bubble.
            if !withdrawn.isEmpty {
                for p in pending where withdrawn.contains(where: { $0.caseInsensitiveCompare(p.id.uuidString) == .orderedSame }) {
                    arrived.append(p)
                }
                pending.removeAll { p in arrived.contains { $0.id == p.id } }
            }
            if pending.count != before {
                onArrived?()
                onArrivedMessages?(arrived)
            }
        }
        let echoedClientIDs = added.compactMap(\.clientMsgID)
        if !echoedClientIDs.isEmpty { onEchoClientMsgIDs?(echoedClientIDs) }
        if var feedback = sendFeedback, feedback.phase != .finished {
            for item in added {
                feedback.echo(item)
                if feedback.answered(by: item) { feedback.finish(feedback.id) }
            }
            // Claude took this send back before answering it: nothing is processing it any more.
            if withdrawn.contains(where: { $0.caseInsensitiveCompare(feedback.id.uuidString) == .orderedSame }) {
                feedback.finish(feedback.id)
            }
            if feedback != sendFeedback { sendFeedback = feedback }
        }
        if !withdrawn.isEmpty { onWithdrawn?(withdrawn) }
        // Streamed items arrive in order: only older pages / reconnect backlogs need the sort.
        if !inOrder { items = Self.ordered(items); invalidateSettled() }
        syncPromptMarkers()
        scheduleRebuild()
        if !fallback { scheduleSave() }
    }

    /// An overlap can carry an older end of a known plan-bearing fold and a start that was previously unloaded.
    private static func earlierFold(_ older: Item, overlaps newer: Item) -> Bool {
        guard let olderEnd = older.fold?.endPosition, let newerEnd = newer.fold?.endPosition else { return false }
        guard (newer.foldStartSeq, newer.part) <= olderEnd, (older.foldStartSeq, older.part) <= newerEnd else { return false }
        return olderEnd < newerEnd || (olderEnd == newerEnd && (newer.seq, newer.part) < (older.seq, older.part))
    }

    private func partialPlanFolds(in items: [Item], incoming: [Item], overlappedBy work: [Item]) -> [Item] {
        guard !work.isEmpty else { return [] }
        let candidates = (items + incoming).filter { $0.fold?.planSnapshot != nil && $0.fold?.isBackground != true }
        guard !candidates.isEmpty else { return [] }
        let positions = work.lazy.map { ($0.seq, $0.part) }
        guard let start = positions.min(by: { $0 < $1 }), let end = positions.max(by: { $0 < $1 }) else { return [] }
        return candidates.filter { item in
            guard let fold = item.fold else { return false }
            let first = (item.foldStartSeq, item.part)
            let last = fold.endPosition
            guard start <= last, first <= end else { return false }
            let overlapping = work.count(where: item.folds)
            return overlapping > 0 && (first < start || end < last || overlapping < fold.items)
        }
    }

    /// A fold stands for the work in its range: what is here of that work (steps, or the same fold over a shorter
    /// range from an older page) gives way to it.
    private func dropFolded(by new: [Item]) -> Bool {
        let folds = new.filter { f in f.kind == .fold && f.fold?.isBackground != true && !items.contains { $0.id == f.id && $0.fold == f.fold } }
        guard !folds.isEmpty else { return false }
        let before = items.count
        items.removeAll { it in it.isWork && folds.contains { $0.folds(it) } }
        guard items.count != before else { return false }
        reindexItems()
        invalidateSettled()
        return true
    }

    /// Real work from an overlapping page replaces the old fold, even when only part of its range has arrived.
    /// `merge` has already transferred any authoritative promotion to that work.
    private func dropOverlappingFolds(by new: [Item]) -> Bool {
        let work = new.filter { $0.isWork && $0.kind != .fold }
        guard !work.isEmpty, items.contains(where: { $0.kind == .fold && $0.fold?.isBackground != true }) else { return false }
        let before = items.count
        items.removeAll { it in it.kind == .fold && it.fold?.isBackground != true && work.contains { it.folds($0) } }
        guard items.count != before else { return false }
        reindexItems()
        invalidateSettled()
        return true
    }

    /// A fold over work opened here that reaches no further than what was opened (`opened`).
    private func stillOpen(_ f: Item) -> Bool {
        guard f.kind == .fold, let was = opened[f.id]?.fold, let now = f.fold else { return false }
        return (now.throughSeq, Item.part(of: now.throughID)) <= (was.throughSeq, Item.part(of: was.throughID))
    }

    /// The work a fold stood for, fetched (`AppModel.unfold`): it takes the fold's place.
    func unfold(_ fold: Item, into work: [Item]) {
        apply(.range(work, fold: fold, more: false))
    }

    func unfoldNative(_ fold: Item, into work: [Item]) {
        guard let i = items.firstIndex(where: { $0.id == fold.id }) else { return }
        let current = items[i]
        if let request = fold.fold, let latest = current.fold, latest.planSnapshot != nil,
           request.endPosition < latest.endPosition || current.foldStartSeq < fold.foldStartSeq {
            return // The work row now requests the longer fold.
        }
        let retained = items.remove(at: i)
        itemRevisions[fold.id] = nil
        opened[fold.id] = retained // the caller may hold an older copy without the latest promotion
        invalidateSettled()
        mergeNative(work.filter { $0.kind != .fold })
        scheduleRebuild()
    }

    @ObservationIgnored private var rebuildScheduled = false
    /// A rebuild is on its way: `blocks` do not hold every item yet (not observed: asked, not watched).
    var isRebuilding: Bool { rebuildScheduled }
    @ObservationIgnored private(set) var rebuildRevision = 0
    /// Appending after a frozen cut leaves its projection reusable. Editing the prefix does not.
    @ObservationIgnored private(set) var prefixRevision = 0

    private func invalidateSettled() {
        settled = nil
        prefixRevision = rebuildRevision + 1
    }

    @ObservationIgnored private var settled: SettledRows?

    /// The rows and blocks of everything before the last exchange, reused while items only grow at the end (a live
    /// session): rebuilding all of them on every event took 30 ms at 1000 exchanges.
    nonisolated struct SettledRows: Sendable {
        var count: Int
        var firstID: String
        var lastID: String
        var rows: [ChatRow]
        var blocks: [ChatBlock]
    }

    /// `buildRows` + `ChatBlock.build`, redoing only what comes after `settled` when that still holds. An exchange
    /// starts at a prompt and nothing before it changes when items are appended — unless a tool result (or a tool's
    /// image) arrives for a call before it; then everything is built again.
    nonisolated static func rebuild(_ items: [Item], settled: SettledRows?) -> (rows: [ChatRow], blocks: [ChatBlock], settled: SettledRows?) {
        // Before the cut at the last message: a picture sent with it comes first in its line, and went to the rows
        // before it, already built (`picturesAfterTheirText`). `buildRows` orders each part again, which changes nothing.
        let items = picturesAfterTheirText(items)
        func full() -> (rows: [ChatRow], blocks: [ChatBlock], settled: SettledRows?) {
            let rows = buildRows(items)
            return (rows, ChatBlock.build(rows), nil)
        }
        guard var cut = items.lastIndex(where: { $0.role == "user" && $0.kind == .text && $0.queued != true }) else { return full() }
        // Several text blocks and images from one input must stay on the same side of the incremental cut.
        while cut > 0, items[cut - 1].isUserInput, items[cut - 1].entry == items[cut].entry { cut -= 1 }
        guard cut > 0, standsAlone(items[cut...]) else { return full() }
        var base = settled
        // Still the same items up to it: an older page or a sorted-in item moves them.
        if let b = base, !(b.count <= cut && items.first?.id == b.firstID && items[b.count - 1].id == b.lastID && standsAlone(items[b.count...])) {
            base = nil
        }
        var rows = base?.rows ?? []
        var blocks = base?.blocks ?? []
        let start = base?.count ?? 0
        if start < cut {
            let more = buildRows(Array(items[start..<cut]))
            rows += more
            blocks += ChatBlock.build(more)
        }
        let next = SettledRows(count: cut, firstID: items[0].id, lastID: items[cut - 1].id, rows: rows, blocks: blocks)
        let tail = buildRows(Array(items[cut...]))
        return (rows + tail, blocks + ChatBlock.build(tail), next)
    }

    /// Every tool result and tool image in the slice belongs to a call in it.
    nonisolated private static func standsAlone(_ items: ArraySlice<Item>) -> Bool {
        var calls = Set<String>()
        for it in items {
            guard let tid = it.toolUseID else { continue }
            if it.kind == .toolUse { calls.insert(tid) } else if !calls.contains(tid) { return false }
        }
        return true
    }

    /// Once the accepted item is ready to draw, its row takes over from the live copy in the same publication.
    private func endLive(_ item: Item) {
        guard hasLiveText else { return }
        if rebuildScheduled { liveEnds = item.id }
        else if Self.isLiveCopy(item, of: liveText, after: liveSince) { showLive("") }
    }

    /// The streamed text as a delta gave it ("": cleared).
    func showLive(_ text: String) {
        setLiveText(text)
        if liveDone { liveDone = false }
        liveStamp += 1
    }

    /// Reconciliation can change the unlanded suffix of a cleared Agent reply without restarting its stream.
    private func setLiveText(_ text: String) {
        let hasText = !text.isEmpty
        if !hasLiveText, hasText { liveSince = items.last?.seq ?? 0 }
        if liveText != text { liveText = text }
        if hasLiveText != hasText { hasLiveText = hasText }
    }

    /// A batch was taken in (`apply`): if it holds the streamed message (`pending`: a newer text kept back to draw), its
    /// live copy goes once its row comes (`endLive`). True when it did: what was kept back is stale now.
    func landed(_ new: [Item], pending: String?) -> Bool {
        let live = pending ?? liveText
        guard let candidate = new.last(where: { itemRevisions[$0.id] != nil && Self.isLiveCopy($0, of: live, after: liveSince) }),
              let accepted = items.last(where: { $0.id == candidate.id }),
              Self.isLiveCopy(accepted, of: live, after: liveSince) else { return false }
        endLive(accepted)
        return true
    }

    /// `item` is the transcript line of the streamed `live` text: the reply (a text item), or the words written before a
    /// tool call, which Claude Code streams as text and records as a thinking block (#1966: their live copy never landed,
    /// and stayed at the end of the chat with its cursor). Written after line `since` (the newest when the text began):
    /// an earlier line that starts the same way (the same first word) is not it.
    nonisolated static func isLiveCopy(_ item: Item, of live: String, after since: Int = 0) -> Bool {
        !live.isEmpty && item.seq > since && item.role == "assistant" && (item.kind == .text || item.kind == .thinking)
            && (item.text ?? "").hasPrefix(live)
    }

    /// The streamed `live` text's line is among `items`, looked for back to the line it began after (`since`), the start of
    /// the turn (the user's message that began it) and at most `window` items: a turn of fifteen tool calls puts the
    /// words before them thirty lines back.
    nonisolated static func holdsLive(_ items: [Item], _ live: String, after since: Int = 0, window: Int = 400) -> Bool {
        liveCopy(in: items, of: live, after: since, window: window) != nil
    }

    nonisolated private static func liveCopy(in items: [Item], of live: String, after since: Int, window: Int = 400) -> Item? {
        for item in items.reversed().prefix(window) {
            if item.seq <= since { break }
            if isLiveCopy(item, of: live, after: since) { return item }
            if item.role == "user", item.kind == .text, item.queued != true { break }
        }
        return nil
    }

    /// A subscription's backlog is in (a new subscription, one made again after the page was hidden, a reconnect that
    /// resumed): a clear that came while this chat was not listening is not sent again (deltas are not replayed), and the
    /// hub sends the live text right after the backlog only while a message is being generated. So what is drawn goes as
    /// a clear makes it go (`clearLive`); a delta that follows takes its place (#1966). An agent's is matched against the
    /// transcript instead (`agentStreamed`).
    func backlogArrived() {
        guard !liveIsAgents, !liveText.isEmpty else { return }
        clearLive(newest: nil)
    }

    /// The stream was cleared (`text`: the newest text streamed). The hub clears it when the turn ends or the next
    /// request starts, and the message's transcript line can come after that: cleared then, the reply was gone until it
    /// did, the chat ending at the message before it. The live copy stays until the item comes (`endLive`), 5 s at most
    /// (a turn cut off before its message was written).
    func clearLive(newest text: String?) {
        if let text, !text.isEmpty, text.hasPrefix(liveText) { setLiveText(text) }
        guard hasLiveText else { return }
        holdLiveUntilItem()
        if let copy = Self.liveCopy(in: items, of: liveText, after: liveSince) { endLive(copy) }
    }

    private func holdLiveUntilItem() {
        guard !liveDone else { return }
        liveDone = true
        let stamp = liveStamp
        Task { @MainActor [weak self] in
            try? await Task.sleep(for: .seconds(5))
            guard let self, self.liveStamp == stamp else { return }
            self.dropLive()
        }
    }

    // MARK: An agent's live reply

    /// A delta as the pacer lets it through (`AppModel`'s `.delta`): an agent's (`agents`) goes through
    /// `agentStreamed`; the headless assistant's is its whole reply so far, "" when it ends (`newest`: a newer text the
    /// pacer kept back).
    func streamed(_ text: String, agents: Bool, newest: String? = nil) {
        if agents {
            agentStreamed(text, newest: newest)
        } else if text.isEmpty {
            clearLive(newest: newest)
        } else if liveText.isEmpty, Self.holdsLive(items, text) {
            // Its line is in already: the text sent again after a backlog (its line came with it), or a last delta
            // after its copy landed. Drawn, it was taken for a new message and its line never ended it (#1966).
            return
        } else {
            showLive(text)
        }
    }

    /// An agent's delta as the pacer lets it through (docs/integrations/claude-integration.md "Live replies
    /// (MessageDisplay)"): its message as Claude shows it, less what the node's transcript had. A clear may arrive
    /// before the answer item, so finish revealing and keep the unlanded text until the corresponding rows publish.
    private func agentStreamed(_ text: String, newest: String?) {
        if !liveIsAgents { liveIsAgents = true }
        if text.isEmpty {
            if let newest, !newest.isEmpty { agentLive = newest }
            if !agentLive.isEmpty { showAgentLive(ending: true) }
            return
        }
        if liveDone {
            liveDone = false
            liveStamp += 1
        }
        agentLive = text
        showAgentLive()
    }

    /// The newest items changed (a push, the latest page, a pull: `apply`, `replace`): an agent's live text is checked
    /// against them again. An older page or an opened fold (`prepend`, `unfold`) never is the reply being written, and
    /// leaves it as it is.
    private func newestArrived() {
        guard liveIsAgents, !agentLive.isEmpty || !liveText.isEmpty else { return }
        showAgentLive()
    }

    /// The live text drops at once: the socket started over, or (an agent's) the chat's subscription ended or started
    /// again (`AppModel.forgetAgentLive`); the hub sends the current one again after its catch-up.
    func dropLive() {
        showLive("")
        agentLive = ""
        agentLiveDue = false
        liveEnds = nil
    }

    private func showAgentLive(ending: Bool = false) {
        if rebuildScheduled {
            // Match the delta against the items only once their rows can take over.
            if ending { holdLiveUntilItem() }
            agentLiveDue = true
        } else {
            publishAgentLive(ending: ending)
        }
    }

    private func publishAgentLive(ending: Bool = false) {
        let want = agentLive.isEmpty ? "" : LiveText.unlandedLive(agentLive, liveTail())
        if ending || liveDone {
            if want.isEmpty { dropLive() }
            else {
                setLiveText(want)
                holdLiveUntilItem()
            }
        } else if want != liveText {
            showLive(want)
        }
    }

    /// The items an agent's live text is checked against: the newest ones, from the latest exchange's opening on (the
    /// check never looks further back) and never before the latest page from the end (older pages are not the reply
    /// being written), with the work of folds opened here folded again, as the page brought it, so that opening a
    /// fold never changes what the live text is.
    private func liveTail() -> [Item] {
        let floor = newestFrom.flatMap { f in items.firstIndex { ($0.seq, $0.part) >= f } } ?? items.startIndex
        let start = max(floor, items.lastIndex { LiveText.opens($0) } ?? floor)
        guard !opened.isEmpty else { return Array(items[start...]) }
        let folds = opened.values.filter { $0.fold != nil }
        var out: [Item] = []
        for it in items[start...] {
            if let f = folds.first(where: { $0.folds(it) }) {
                if out.last?.id != f.id { out.append(f) }
            } else {
                out.append(it)
            }
        }
        return out
    }

    /// Coalesces events into one background worker; only a current snapshot is published on the main actor.
    private func scheduleRebuild() {
        rebuildRevision += 1
        guard !rebuildScheduled else { return }
        rebuildScheduled = true
        Task { [weak self] in
            guard let self else { return }
            while true {
                let revision = self.rebuildRevision
                let items = self.items, settled = self.settled
                let (built, images, tasks) = await Task.detached(priority: .userInitiated) {
                    // The viewer pages through the pictures drawn: not those of a withdrawn message (#24231).
                    (ChatStore.rebuild(items, settled: settled), items.compactMap { $0.isWithdrawn ? nil : $0.image }, TaskIndex.build(items))
                }.value
                guard revision == self.rebuildRevision else { continue }
                self.rows = built.rows
                self.blocks = built.blocks
                // The sent messages' rows are in: their local copies go in the same pass.
                if !self.arriving.isEmpty { self.arriving = [] }
                // The streamed message's row is in: its live copy goes in the same pass (a newer one that started
                // meanwhile stays).
                if let ended = self.liveEnds {
                    self.liveEnds = nil
                    if let item = items.last(where: { $0.id == ended }), Self.isLiveCopy(item, of: self.liveText, after: self.liveSince) {
                        self.showLive("")
                    }
                }
                // An agent's live text that waited for these rows (`showAgentLive`): in the same pass.
                if self.agentLiveDue {
                    self.agentLiveDue = false
                    self.publishAgentLive()
                }
                // No item changed since the snapshot (same revision): these blocks hold everything loaded so far.
                if self.backlogBuilt != self.loadedOnce { self.backlogBuilt = self.loadedOnce }
                self.blocksWindow = self.makeBlocksWindow(items: items, hasMore: self.hasMore, loadedOnce: self.loadedOnce, anchored: self.anchored, partial: self.partial)
                self.settled = built.settled
                if images.map(\.identity) != self.images.map(\.identity) { self.images = images }
                if tasks != self.tasks { self.tasks = tasks }
                self.version += 1
                self.rebuildScheduled = false
                return
            }
        }
    }

    /// Match the app snapshot cadence. Tail selection, encoding and comparison all happen on the disk queue.
    @ObservationIgnored private let cacheSaver = Throttle(gap: .seconds(60))
    @ObservationIgnored private var keepsCache = true
    /// A continuation from a different history cannot replace the cached tail until a baseline arrives.
    @ObservationIgnored private var awaitsCacheBaseline = false

    func flushCache() { cacheSaver.flush() }

    func stopCaching() {
        keepsCache = false
        cacheSaver.cancel()
    }

    private func scheduleSave() {
        guard keepsCache, !awaitsCacheBaseline, !partial, !hasFallbackItems else { return }
        cacheSaver.run { [weak self] in
            guard let self, self.keepsCache, !self.awaitsCacheBaseline, !self.partial, !self.hasFallbackItems else { return }
            ChatCache.queueSave(key, items: items, hasMore: hasMore, history: history, covered: covered,
                                committedToSeq: committedToSeq, clearFloorSeq: clearFloorSeq, in: cacheFolder)
        }
    }

    /// Lazy images learn where to fetch their bytes from, and so do those a fold says its work looked at. Every way
    /// items come in (a page, a push, the disk cache, the background sync) passes here, so the view feedback goes too.
    nonisolated static func withImageRefs(_ items: [Item], _ key: SessionKey) -> [Item] {
        let items = withoutViewFeedback(items)
        guard items.contains(where: { $0.image?.lazy == true || $0.fold?.images?.isEmpty == false }) else { return items }
        return items.map { it in
            var it = it
            if it.image?.lazy == true { it.image?.ref = ImageRef.make(key, item: it.id) }
            if let images = it.fold?.images {
                it.fold?.images = images.map { im in
                    var im = im
                    if let id = im.itemID { im.ref = ImageRef.make(key, item: id) }
                    return im
                }
            }
            return it
        }
    }

    /// Starts over from the latest page: what came in between was too much to fetch, and a hole would never fill.
    func replace(with latest: [Item], hasMore: Bool, span: ItemSpan = ItemSpan(), fallback: Bool = false) {
        apply(.batch(.reloaded, items: latest, span: span, hasMore: hasMore, fallback: fallback))
    }

    func replaceNative(with latest: [Item], hasMore: Bool, span: ItemSpan = ItemSpan(), fallback: Bool = false) {
        guard acceptsClearBoundary(span) else { return }
        adoptClearBoundary(span)
        let latest = latest.publicRefusals()
        arrivedAt = .now
        defer { newestArrived() }
        let pendingHistory = reloadingHistory
        let pendingReplayNext = reloadingPrefixNextFrom
        let previousHasMore = self.hasMore
        clearPendingReload()
        prefixReplay = nil
        if !fallback {
            awaitsCacheBaseline = false
            rereadThrough = nil
        }
        // Pushes that came in while the page was on its way, past what it holds, stay (the next push finds the hole
        // between, if any). Not after another history (those seqs belong to the old file), and not when an
        // uncommitted synthetic projection shrank on persistence (those higher seqs are obsolete projections).
        let sameHistory = span.history == nil || span.history == history
        let hadFallbackItems = hasFallbackItems
        let priorItemsByID = sameHistory
            ? Dictionary(items.map { ($0.id, $0) }, uniquingKeysWith: { _, latest in latest })
            : [:]
        let priorOpenedFolds = sameHistory ? Array(opened.values) : []
        let syntheticShrank = !fallback && committedToSeq != nil && span.to.map { $0 < covered } == true
        let keep = sameHistory ? items.filter {
            if showingEarlierHistory && $0.seq <= (clearFloorSeq ?? 0) { return true }
            guard !syntheticShrank, !hadFallbackItems else { return false }
            let through = $0.fold?.planSnapshot != nil ? $0.fold?.throughSeq ?? $0.seq : $0.seq
            return through > (span.to ?? .max)
        } : []
        resets += 1
        invalidateSettled()
        items = []
        itemRevisions = [:]
        opened = [:]
        branchGroupsByItemID = [:]
        backgroundFoldStates = [:]
        newestFrom = latest.first.map { ($0.seq, $0.part) }
        if fallback {
            // Degraded fallback pages never claim authoritative anchor, clear page errors, or lock upward paging.
            partial = true
            hasFallbackItems = true
            cacheSaver.cancel()
            self.hasMore = previousHasMore || hasMore
            if !sameHistory {
                // Switching generations on a degraded fallback must drop old-generation cursors and watermarks so
                // the next authoritative page cannot evaluate overlap or shrink against the previous history.
                liveSince = 0
                covered = 0
                committedToSeq = nil
                rereadThrough = nil
                loadedOnce = false
                anchored = false
                awaitsCacheBaseline = true
            }
        } else {
            partial = false
            hasFallbackItems = false
            anchored = true
            self.hasMore = hasMore
            clearItemsLoadError()
        }
        if let h = span.history { history = h }
        mergeNative(latest, backlog: !fallback && span.clearFloorSeq != nil, fallback: fallback,
                    authoritative: !fallback, publishUnchangedWindow: false, replacedByID: priorItemsByID,
                    replacedOpenedFolds: priorOpenedFolds)
        if !keep.isEmpty {
            mergeNative(keep, fallback: fallback, authoritative: false, publishUnchangedWindow: false,
                        replacedByID: priorItemsByID, replacedOpenedFolds: priorOpenedFolds)
        }
        if !fallback {
            covered = span.to ?? lastSeq
            updateCommitted(span.committedToSeq, authoritativeTail: true)
        }
        let replayThrough = stableCovered
        if self.hasMore, let nextFrom = pendingReplayNext,
           pendingHistory == nil || span.history == nil || pendingHistory == span.history,
           nextFrom < replayThrough {
            prefixReplay = (through: replayThrough, nextFrom: nextFrom)
        }
        syncPromptMarkers()
        if !fallback { scheduleSave() } // also when a replacement page is empty
        scheduleRebuild()
    }

    /// The node's `<persona-view-errors>` feedback after the assistant's snapshot (its last rich views failed their
    /// check) is for the model, not the user's words: an older hub (#4315) gave it as a user item of its own, the line's
    /// block before the message, or at the start of the message, and the bubble showed its raw tags. Taken out of user
    /// text; an item left with nothing goes.
    nonisolated static func withoutViewFeedback(_ items: [Item]) -> [Item] {
        guard items.contains(where: { $0.role == "user" && $0.kind == .text && ($0.text ?? "").contains("<persona-view-errors") }) else { return items }
        return items.compactMap { it in
            guard it.role == "user", it.kind == .text, let text = it.text, text.contains("<persona-view-errors") else { return it }
            let left = text.replacingOccurrences(of: #"<persona-view-errors\b[^>]*>[\s\S]*?</persona-view-errors>\s*"#,
                                                 with: "", options: .regularExpression)
            guard !left.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
            var it = it
            it.text = left
            return it
        }
    }

    /// Items in transcript order: by line, then by block within the line (ids end in "#<block>"; "#10" after "#2").
    nonisolated static func ordered(_ items: [Item]) -> [Item] {
        items.sorted { ($0.seq, $0.part) < ($1.seq, $1.part) }
    }

    func prepend(_ older: [Item], hasMore: Bool) {
        _ = apply(.batch(.older, items: older, span: ItemSpan(), hasMore: hasMore))
    }

    func prependNative(_ older: [Item], hasMore: Bool) {
        let changed = self.hasMore != hasMore
        self.hasMore = hasMore
        if older.isEmpty {
            if changed { scheduleSave() }
            return
        }
        mergeNative(older)
    }

    // MARK: Server background fold expansion (session memory)

    func setBackgroundFoldLoading(_ id: String) {
        if backgroundFoldStates[id] != .loading { backgroundFoldStates[id] = .loading }
    }

    func setBackgroundFoldFailed(_ id: String, message: String) {
        let stem = message.isEmpty ? String(localized: "Failed to load background details [Background Fold]") : message
        backgroundFoldStates[id] = .failed(stem)
    }

    /// Applies one lazily fetched page of a server background fold; successive pages append into the same session cache.
    func applyBackgroundFoldPage(_ id: String, page: ExpandedBackgroundFold, continuation: Bool) {
        let existing = continuation ? loadedBackgroundFold(id)?.items ?? [] : []
        let items = Self.mergedBackgroundFoldItems(existing, normalizedBackgroundFoldItems(page.items))
        backgroundFoldStates[id] = .loaded(ExpandedBackgroundFold(items: items, more: page.more, nextFrom: page.nextFrom))
    }

    func loadedBackgroundFold(_ id: String) -> ExpandedBackgroundFold? {
        if case .loaded(let loaded) = backgroundFoldStates[id] { return loaded }
        return nil
    }

    /// Replaces an inner work fold inside an expanded server background fold with its fetched work, staying in session memory.
    @discardableResult
    func expandBackgroundFoldInner(_ parentID: String, fold: Item, items: [Item]) -> Bool {
        guard let current = loadedBackgroundFold(parentID) else { return false }
        let work = normalizedBackgroundFoldItems(items.filter { fold.folds($0) && $0.kind != .fold })
        guard !work.isEmpty else { return false }
        let kept = current.items.filter { item in
            item.id != fold.id && !(item.isWork && fold.folds(item))
        }
        let merged = Self.mergedBackgroundFoldItems(kept, work)
        backgroundFoldStates[parentID] = .loaded(ExpandedBackgroundFold(items: merged, more: current.more, nextFrom: current.nextFrom))
        return true
    }

    /// Every normal transcript path keeps items in this normalized form: public refusal words (#4489), no
    /// `<persona-view-errors>` feedback from older hubs (#4315), and lazy image refs for the chat's hub group (#1555).
    /// Background fold details live in session memory instead of `items`, so they pass through the same normalization.
    private func normalizedBackgroundFoldItems(_ items: [Item]) -> [Item] {
        Self.withImageRefs(items.publicRefusals(), key)
    }

    private static func mergedBackgroundFoldItems(_ existing: [Item], _ batch: [Item]) -> [Item] {
        guard !batch.isEmpty else { return existing }
        var byID: [String: Item] = [:]
        for item in existing { byID[item.id] = item }
        for item in batch { byID[item.id] = item }
        return ordered(Array(byID.values))
    }

    /// Live preview: the lines Claude is currently printing, cut above the input box.
    var livePreview: [String] { ScreenParser.activity(screen) }
    var spinnerLine: String? { ScreenParser.spinner(screen) }

    /// Pictures the user sent come after the text of their message. claude -p writes a message sent to Persona with its
    /// pictures first (image blocks, then the text), where a picture pasted in an Agents chat comes after the text:
    /// first, a picture went to the exchange before its own message (into its work, out of sight) and the chat no
    /// longer showed what was sent once the transcript's copy replaced the one being sent.
    /// A picture after a text of its line is in place and stays there, so a second pass changes nothing: `rebuild` orders
    /// the items and `buildRows` orders them again, and a picture before two text blocks went on behind the second (#8706).
    nonisolated static func picturesAfterTheirText(_ items: [Item]) -> [Item] {
        func isPhoto(_ it: Item) -> Bool { it.kind == .image && it.role == "user" && it.toolUseID == nil }
        guard items.contains(where: isPhoto) else { return items }
        var out: [Item] = []
        out.reserveCapacity(items.count)
        var held: [Item] = [] // the pictures of one line, waiting for its text
        var texted: Int? // the line of the last text: a picture of that line after it is in place
        for it in items {
            if isPhoto(it) {
                if let first = held.first, first.seq != it.seq { out += held; held.removeAll() }
                if it.seq == texted { out.append(it) } else { held.append(it) }
                continue
            }
            let isText = it.kind == .text && it.role == "user"
            if isText { texted = it.seq }
            if let first = held.first {
                if isText, it.seq == first.seq {
                    out.append(it) // the message, then its pictures
                    out += held
                    held.removeAll()
                    continue
                }
                out += held
                held.removeAll()
            }
            out.append(it)
        }
        return out + held
    }

    /// A compaction is one divider: Claude Code writes the boundary (the hub's 「上下文已压缩」, Codex's too), then the summary
    /// it carries on with (「已从压缩的上下文继续」), and after an idle one a note about it ("Compacted while idle…").
    /// The boundary keeps the others as its notes; they are no rows of their own. A summary whose boundary is on an
    /// older page stands in for it.
    nonisolated static let compactedText = "上下文已压缩" // i18n-ignore: matches the hub's notice
    nonisolated static let continuedText = "已从压缩的上下文继续" // i18n-ignore: matches the hub's notice
    nonisolated static func compactions(_ items: [Item]) -> [Item] {
        func isNotice(_ it: Item, _ text: String) -> Bool { it.kind == .notice && it.task == nil && it.wake != true && it.text == text }
        func isIdleNote(_ it: Item) -> Bool { it.kind == .notice && (it.text ?? "").hasPrefix("Compacted while idle") }
        guard items.contains(where: { $0.compact != nil || isNotice($0, compactedText) || isNotice($0, continuedText) }) else { return items }
        var out: [Item] = []
        out.reserveCapacity(items.count)
        var open: Int? // the boundary in `out` that the notes after it still join
        for it in items {
            if it.compact != nil || isNotice(it, compactedText) {
                var b = it
                var c = it.compact ?? Compaction()
                c.notes = (c.notes ?? []) + [it.text ?? compactedText]
                b.compact = c
                out.append(b)
                open = out.count - 1
                continue
            }
            if isNotice(it, continuedText) || isIdleNote(it) {
                if let i = open {
                    out[i].compact?.notes?.append(it.text ?? "")
                    if isIdleNote(it) { out[i].compact?.trigger = "idle" }
                    continue
                }
                if isNotice(it, continuedText) { // its boundary is not here
                    var b = it
                    b.compact = Compaction(notes: [it.text ?? continuedText])
                    out.append(b)
                    open = out.count - 1
                    continue
                }
            }
            open = nil // anything else ends it
            out.append(it)
        }
        return out
    }

    nonisolated static func buildRows(_ items: [Item]) -> [ChatRow] {
        // A message Claude Code took back unanswered (#24231) stays in `items` for history and search, but is no row:
        // not a sent bubble, and so never the start of a turn (`ChatBlock.build`), its work line, or a reply awaited
        // (`ChatAwaitingTurn`, which reads the newest block). Every row and block of a chat is built here.
        let items = compactions(picturesAfterTheirText(items.contains(where: \.isWithdrawn) ? items.filter { !$0.isWithdrawn } : items))
        var results: [String: [Item]] = [:]
        var images: [String: [ImagePayload]] = [:]
        var unpairedPlans: Set<String> = []
        for it in items {
            guard let tid = it.toolUseID else { continue }
            if it.kind == .toolResult {
                results[tid, default: []].append(it)
                if it.planSnapshot != nil { unpairedPlans.insert(tid) }
            }
            if it.kind == .image, let img = it.image { images[tid, default: []].append(img) }
        }
        if !unpairedPlans.isEmpty {
            unpairedPlans.subtract(items.lazy.filter { $0.kind == .toolUse }.compactMap(\.toolUseID))
        }
        var rows: [ChatRow] = []
        var run: [ToolStep] = []
        var pendingThoughts: [Item] = []

        func flushThoughts(asRows: Bool) {
            if asRows { rows.append(contentsOf: pendingThoughts.map { .thinking($0) }) }
            else { run.append(contentsOf: pendingThoughts.map { .thought($0) }) }
            pendingThoughts.removeAll()
        }
        func flushRun() {
            if !run.isEmpty { rows.append(.tools(run)); run.removeAll() }
        }

        for it in items {
            switch it.kind {
            case .toolUse:
                flushThoughts(asRows: run.isEmpty)
                let deliveries = it.toolUseID.flatMap { results[$0] } ?? []
                let agent = it.toolName == "Agent" || it.toolName == "Task"
                var call = ToolCall(use: it, result: deliveries.last, results: agent ? deliveries : [],
                                    agentStatus: deliveries.last(where: { $0.task?.kind == "agent" }).map { $0.task?.status ?? "" })
                call.images = it.toolUseID.flatMap { images[$0] } ?? []
                call.toolViews = deliveries.flatMap { $0.toolViews ?? [] }
                run.append(.call(call))
            case .thinking:
                pendingThoughts.append(it)
            case .fold:
                flushThoughts(asRows: run.isEmpty)
                if it.fold?.isBackground == true {
                    flushRun()
                    rows.append(.backgroundFold(it))
                } else {
                    run.append(.folded(it))
                }
            case .toolResult:
                if it.planSnapshot != nil, (it.toolUseID.map(unpairedPlans.contains) ?? true) {
                    run.append(.planResult(it))
                }
                if it.task?.kind == "agent", it.wake == true {
                    flushThoughts(asRows: run.isEmpty)
                    flushRun()
                    rows.append(.notice(it))
                }
                continue
            case .image where it.toolUseID != nil:
                continue
            default:
                if run.isEmpty { flushThoughts(asRows: true) } else { flushThoughts(asRows: false); flushRun() }
                switch it.kind {
                case .text: rows.append(it.role == "user" ? .user(it) : .assistant(it))
                case .notice: rows.append(.notice(it))
                case .recap: rows.append(.recap(it))
                case .image: rows.append(.image(it))
                default: break
                }
            }
        }
        if !run.isEmpty {
            flushThoughts(asRows: false)
            flushRun()
        } else {
            flushThoughts(asRows: true)
        }
        return rows
    }
}

/// Extracts useful bits from Claude Code's terminal screen.
nonisolated enum ScreenParser {
    private static let spinnerGlyphs: Set<Character> = ["✻", "✶", "✳", "✢", "✽", "·", "*", "⏺", "◐", "◓", "◑", "◒"]

    /// "Cogitating… (12s · ↓ 3.2k tokens)" from the status line above the input box.
    static func spinner(_ screen: String) -> String? {
        for line in screen.split(separator: "\n", omittingEmptySubsequences: true).reversed() {
            let t = line.trimmingCharacters(in: .whitespaces)
            guard let first = t.first, spinnerGlyphs.contains(first), t.contains("…") else { continue }
            var s = String(t.dropFirst()).trimmingCharacters(in: .whitespaces)
            s = s.replacingOccurrences(of: " · esc to interrupt", with: "").replacingOccurrences(of: "esc to interrupt", with: "")
            return s.replacingOccurrences(of: "()", with: "").trimmingCharacters(in: .whitespaces)
        }
        return nil
    }

    /// The last few content lines above the prompt box (what is streaming right now).
    static func activity(_ screen: String, max: Int = 8) -> [String] {
        var lines = screen.components(separatedBy: "\n")
        // Cut at the first horizontal rule from the bottom that starts the input box.
        if let idx = lines.lastIndex(where: { isRule($0) }), let top = lines[..<idx].lastIndex(where: { isRule($0) }) {
            lines = Array(lines[..<top])
        } else if let idx = lines.lastIndex(where: { isRule($0) }) {
            lines = Array(lines[..<idx])
        }
        let content = lines
            .map { $0.replacingOccurrences(of: "\u{00a0}", with: " ") }
            .filter { line in
                let t = line.trimmingCharacters(in: .whitespaces)
                return !t.isEmpty && spinner(t) == nil
            }
        return Array(content.suffix(max))
    }

    /// Terminal lines as text to read: the tree / box glyphs Claude Code draws in front of tool output (⎿ └ │ ├) and
    /// the indent go, blank lines too; at most `max` lines.
    static func plainLines(_ text: String, max: Int) -> String {
        let glyphs = CharacterSet(charactersIn: "⎿└├│┃╰╭╮╯┌┐┘ \t\u{00a0}")
        let lines = text.components(separatedBy: "\n")
            .map { String($0.unicodeScalars.drop { glyphs.contains($0) }) }
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .filter { !$0.isEmpty }
        return lines.prefix(max).joined(separator: "\n")
    }

    /// What a terminal with no dialog to read waits on: the last tool call on the screen ("⏺ Bash(git rebase …)")
    /// and the last line of its output, as plain text; nil when there is neither.
    static func waitingOn(_ screen: String) -> String? {
        let lines = activity(screen, max: 40)
        guard let call = lines.lastIndex(where: { $0.trimmingCharacters(in: .whitespaces).hasPrefix("⏺") }) else {
            let tail = plainLines(lines.suffix(2).joined(separator: "\n"), max: 2)
            return tail.isEmpty ? nil : tail
        }
        let head = lines[call].trimmingCharacters(in: .whitespaces).dropFirst().trimmingCharacters(in: .whitespaces)
        let last = plainLines(lines[(call + 1)...].suffix(1).joined(separator: "\n"), max: 1)
        return last.isEmpty ? head : head + "\n" + last
    }

    static func isRule(_ line: String) -> Bool {
        let t = line.trimmingCharacters(in: .whitespaces)
        return t.count > 20 && t.allSatisfy { $0 == "─" || $0 == "━" || $0 == "-" }
    }

    /// A choice the terminal is waiting on (AskUserQuestion without the hook, a permission prompt…), read off the
    /// screen: its header chip, the question, numbered options with their descriptions.
    struct Dialog: Equatable, Sendable {
        enum Kind: Equatable, Sendable { case plain, typeSomething, chat }
        struct Option: Equatable, Sendable {
            var key: String
            var label: String
            var detail: String?
            var kind: Kind = .plain
            /// Ticked at the computer (a multi-select box), or an answered question's pick.
            var checked = false
            /// What is typed into the free-text field.
            var text: String?
        }
        /// A step of a multi-question AskUserQuestion: the TUI's tab bar 「←  ☐ 审核策略  ✔ 推送代码  ✔ Submit  →」.
        struct Step: Equatable, Sendable {
            var label: String
            var done: Bool
        }
        var header: String?
        var question: String
        /// Lines above the question that belong to it (the command a permission prompt is about).
        var detail: String?
        var options: [Option]
        /// The questions of a multi-question dialog, from its tab bar (taken out of `detail`, where it read as text).
        var steps: [Step] = []
        /// A multi-select question (the hub's reading): boxes sent together by the `submit` row ("Submit" / "Next").
        var multi = false
        var submit: String?
        /// The tab that submits every answer ("Review your answers"); incomplete: a question has none yet.
        var review = false
        var incomplete = false
        /// A permission prompt for a shell command, as the hub reads it (#5266): nil for any other dialog, and from a hub
        /// before it.
        var commandAsk: CommandAsk?

        init(header: String?, question: String, detail: String?, options: [Option]) {
            self.header = header
            self.question = question
            self.options = options
            let (steps, rest) = ScreenParser.steps(in: detail)
            self.steps = steps
            self.detail = rest
        }
    }

    /// The tab bar of a multi-question dialog out of the lines above the question: its steps (Submit dropped), and the
    /// lines left (nil when none).
    static func steps(in detail: String?) -> ([Dialog.Step], String?) {
        guard let detail, !detail.isEmpty else { return ([], nil) }
        let marks: Set<Character> = ["☐", "□", "☒", "✔", "◻", "■", "✓"]
        var steps: [Dialog.Step] = []
        var rest: [String] = []
        for line in detail.components(separatedBy: "\n") {
            let count = line.filter { marks.contains($0) }.count
            guard count >= 2 || (count >= 1 && (line.contains("←") || line.contains("→"))) else { rest.append(line); continue }
            var label = "", mark: Character?
            func flush() {
                let t = label.trimmingCharacters(in: .whitespaces)
                if let m = mark, !t.isEmpty, t.lowercased() != "submit" { steps.append(.init(label: t, done: m == "☒" || m == "✔" || m == "■" || m == "✓")) }
                label = ""
            }
            for c in line where c != "←" && c != "→" {
                if marks.contains(c) { flush(); mark = c } else { label.append(c) }
            }
            flush()
        }
        return (steps, rest.isEmpty ? nil : rest.joined(separator: "\n"))
    }

    /// The dialog at the bottom of the screen, or nil when there is none (plain options or none at all).
    static func dialog(_ screen: String) -> Dialog? {
        let lines = screen.components(separatedBy: "\n")
        // Numbered rows: (line index, number, label, indent of the label).
        var rows: [(i: Int, n: Int, label: String, indent: Int)] = []
        for (i, raw) in lines.enumerated() {
            var t = Substring(raw)
            let lead = t.prefix { $0 == " " }.count
            t = t.dropFirst(lead)
            var indent = lead
            if t.hasPrefix("❯") || t.hasPrefix(">") {
                t = t.dropFirst()
                let sp = t.prefix { $0 == " " }.count
                t = t.dropFirst(sp)
                indent += 1 + sp
            }
            guard let dot = t.firstIndex(of: "."), let n = Int(t[..<dot]), (1...9).contains(n) else { continue }
            let after = t[t.index(after: dot)...]
            guard after.hasPrefix(" ") else { continue }
            let label = after.trimmingCharacters(in: .whitespaces)
            guard !label.isEmpty else { continue }
            rows.append((i, n, label, indent + t.distance(from: t.startIndex, to: dot) + 2))
        }
        // The last run 1, 2, 3… is the live dialog.
        guard let start = rows.lastIndex(where: { $0.n == 1 }) else { return nil }
        var block = [rows[start]]
        for r in rows[(start + 1)...] where r.n == block.last!.n + 1 { block.append(r) }
        guard block.count >= 2 else { return nil }

        // Claude Code draws "Chat about this" last and the free-text field right above it ("Type something." until
        // something is typed): a choice of the agent's only named like either stays a choice (#38023).
        let last = block.count - 1
        let chat = block[last].label.lowercased() == "chat about this"
        let fieldAt = chat ? last - 1 : last
        var options: [Dialog.Option] = []
        for (k, r) in block.enumerated() {
            let end = k + 1 < block.count ? block[k + 1].i : min(lines.count, r.i + 6)
            var detail: [String] = []
            for line in lines[(r.i + 1)..<end] {
                let lead = line.prefix { $0 == " " }.count
                let t = line.trimmingCharacters(in: .whitespaces)
                if t.isEmpty || isRule(t) || lead < r.indent - 1 { if !detail.isEmpty { break } else { continue } }
                detail.append(t)
            }
            let lower = r.label.lowercased()
            let kind: Dialog.Kind = k == last && chat ? .chat
                : k == fieldAt && (lower == "type something" || lower == "type something.") ? .typeSomething : .plain
            options.append(Dialog.Option(key: String(r.n), label: r.label, detail: detail.isEmpty ? nil : joinWrapped(detail), kind: kind))
        }

        // Above the options, up to the rule that opens the dialog.
        let first = block[0].i
        var top = 0
        for i in stride(from: first - 1, through: 0, by: -1) where isRule(lines[i]) { top = i + 1; break }
        var header: String?
        var quoted: [String] = []
        var plain: [String] = []
        for line in lines[top..<first] {
            let t = line.trimmingCharacters(in: .whitespaces)
            if t.isEmpty { continue }
            if let c = t.first, "☐□☒✔◻■".contains(c) {
                header = t.dropFirst().trimmingCharacters(in: .whitespaces)
            } else if t.hasPrefix("│") || t.hasPrefix("|") {
                quoted.append(t.dropFirst().trimmingCharacters(in: .whitespaces))
            } else {
                plain.append(t)
            }
        }
        let question: String
        var detail: String?
        if !quoted.isEmpty {
            question = joinWrapped(quoted)
            if !plain.isEmpty { detail = plain.joined(separator: "\n") }
        } else if let last = plain.last {
            question = last
            if plain.count > 1 { detail = plain.dropLast().joined(separator: "\n") }
        } else {
            question = header ?? ""
            if header != nil { header = nil }
        }
        return Dialog(header: header, question: question, detail: detail, options: options)
    }

    /// Rows the terminal wrapped, back into one text: no space where a row ended inside CJK text.
    static func joinWrapped(_ rows: [String]) -> String {
        var out = ""
        for r in rows {
            if let last = out.last, let next = r.first, !(last.isCJK || next.isCJK) { out += " " }
            out += r
        }
        return out
    }

    /// Numbered options on a TUI dialog ("❯ 1. Yes", "2. No") → (number, label).
    static func options(_ screen: String) -> [(key: String, label: String, selected: Bool)] {
        var out: [(String, String, Bool)] = []
        for raw in screen.components(separatedBy: "\n") {
            var t = raw.trimmingCharacters(in: .whitespaces)
            var selected = false
            if t.hasPrefix("❯") { selected = true; t = String(t.dropFirst()).trimmingCharacters(in: .whitespaces) }
            guard let dot = t.firstIndex(of: "."), let n = Int(t[..<dot]), n >= 1, n <= 9 else { continue }
            let label = t[t.index(after: dot)...].trimmingCharacters(in: .whitespaces)
            guard !label.isEmpty else { continue }
            out.append((String(n), label, selected))
        }
        // Keep only the trailing contiguous 1…N block (the active dialog).
        if let lastOne = out.lastIndex(where: { $0.0 == "1" }) { out = Array(out[lastOne...]) }
        return out
    }
}

/// On-disk copy of each conversation's last exchanges (Caches/chats), so opening or switching to a chat never
/// shows a blank page while the hub catches up.
nonisolated enum ChatCache {
    private struct Entry: Codable, Sendable {
        var items: [Item]
        var hasMore: Bool
        var history: String?
        var covered: Int?
        var clearFloorSeq: Int?
    }
    private static let maxBytes = 6 << 20
    /// The caches folder holding the copies. v2: items carry `wake`; older copies would keep the merged turns until
    /// they scrolled out. v3: notices carry `task` (a page's copy of an item never replaces the cached one: old
    /// notices stayed centered blocks). v4: Codex unknown events are retained and external sources have distinct identities.
    /// v5: several groups of hubs (docs/protocol/multi-hub.md): the default group's copies at the top, another group's in
    /// `group-<id>/`. v6: a Feishu /agent request's first message is rewritten by the hub (its instructions in a
    /// <persona-context> block, #876), so v5's copies would keep showing the old text: they are dropped, not moved
    /// (`dropOlder`). v7: items carry `client_msg_id`, the message sent from the phone they came from (#968).
    /// v8: folds carry the images their work looked at (`Fold.images`); v7's folds had none, and their turns no strip.
    /// v9: user lines Persona typed in for the model carry `injected` (docs/protocol/protocol.md「Messages injected by Persona」, #2358).
    /// v10: a background workflow's end notice is kind `workflow` (#3731) and the hub gives it in the App's language
    /// (#5511); v9's copies would keep its Chinese text for English and Japanese users. v11: folds carry the task
    /// lists their calls left (`Fold.tasks`), the chat's plan while its TodoWrite is folded (#5602).
    /// v12: relayed and automated assistant input retains additive source metadata.
    /// v13: cached tails count user questions, not automatic supervision; discard the old shallow tails.
    /// v14: injected supervision levels and folded promotion are retained, including client evidence on replaced folds.
    /// v16: tool results carry `outcome` (docs/protocol/protocol.md "Tool outcomes", #4303); older copies have none, and
    /// their denied or interrupted calls would stay red.
    /// v17: refusal notices carry `model_refusal` and their text is the refusal's words (#4489); an older hub made it the
    /// record's whole line, which v16's copies would keep showing.
    /// v18: Codex commentary is assistant text rather than thinking; older cached items would keep hiding mid-turn answers.
    /// v19: Paseo's input to an agent is another session's message, a subagent's task note or a notice (#8220); v18's
    /// copies would keep the raw <paseo-system> envelopes as the user's bubbles.
    /// v20: Codex sleeps, subagent activity and subagent waits are tool calls, not notices (#10436); v19's copies would
    /// keep the notice under the call's id.
    /// v21: pages retain silent finish receipts, and narration stays distinguishable from a final reply.
    /// v22: replies retain the model that wrote each assistant item; older copies could not mark model changes.
    /// v23: Codex image generation completions are Read items; older copies keep their notices without the image strip.
    /// v24: tool_result and fold items carry out-of-band tool_views (interactive maps, etc.); older copies omit them.
    /// v25: folds retain `changes` for completed Agent turn Changed Files cards (#12016); older copies lacked `changes`.
    /// v26: tool results and folds retain the plan snapshots that came with them.
    /// Bump it whenever the item structure or the text the hub gives an item changes.
    // v27 omits private extension cards from the transcript. Discard pre-filter disk copies.
    // v28: folds carry optional scope/rounds/categories for server background placeholders (Phase 4A).
    static let folder = "chats-v28"

    /// Once per launch, before the first copy is read or written (a static let runs once, on whichever thread asks first).
    private static let dropOlder: Void = {
        guard let base = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first else { return }
        // Off the caller's thread (often the main actor): the current folder is never among them, so nothing waits for it.
        Task.detached(priority: .utility) { removeOlderFolders(in: base) }
    }()

    /// Removes every older version's folder in `base`, not only the one right before: a phone that skipped versions
    /// between installs kept each skipped one's copies, read by nothing (#8340).
    static func removeOlderFolders(in base: URL) {
        let names = (try? FileManager.default.contentsOfDirectory(atPath: base.path)) ?? []
        for name in names where name != folder && isFolder(name) {
            try? FileManager.default.removeItem(at: base.appending(path: name))
        }
    }

    /// Whether a caches folder is one of ChatCache's, this version or an older one ("chats", "chats-v<N>"): what
    /// Settings › Storage counts under 「Agent 对话」.
    static func isFolder(_ name: String) -> Bool {
        guard name != "chats" else { return true }
        guard name.hasPrefix("chats-v") else { return false }
        let version = name.dropFirst("chats-v".count)
        return !version.isEmpty && version.allSatisfy { $0.isASCII && $0.isNumber }
    }

    /// The default group's copies where they always were; another group's in a folder of its own (docs/protocol/multi-hub.md:
    /// the same machine and session ids can be in two groups).
    private static func url(_ key: SessionKey, in root: URL?) -> URL? {
        guard let dir = directory(key.group, in: root) else { return nil }
        let safe = "\(key.machineID)_\(key.sessionID)".map { $0.isLetter || $0.isNumber || $0 == "-" || $0 == "_" ? $0 : "_" }
        return dir.appending(path: String(safe) + ".json")
    }

    private static func directory(_ group: String, in root: URL?) -> URL? {
        // An isolated model owns its cache too; late saves must never target another model's disk.
        if root == nil { _ = dropOlder }
        guard let base = root ?? FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first else { return nil }
        let dir = base.appending(path: folder)
        guard !group.isEmpty else { return dir }
        let safe = group.map { $0.isLetter || $0.isNumber || $0 == "-" || $0 == "_" ? $0 : "_" }
        return dir.appending(path: "group-" + String(safe))
    }

    /// A group that is gone: its copies go too (the default group's: the files at the top, not the other groups' folders).
    static func removeGroup(_ group: String, in root: URL? = nil) {
        guard let dir = directory(group, in: root) else { return }
        guard group.isEmpty else { try? FileManager.default.removeItem(at: dir); return }
        let files = (try? FileManager.default.contentsOfDirectory(at: dir, includingPropertiesForKeys: nil)) ?? []
        for f in files where f.pathExtension == "json" { try? FileManager.default.removeItem(at: f) }
    }

    private struct CacheLocation: Hashable, Sendable {
        let key: SessionKey
        let root: URL?
    }

    struct Snapshot: Equatable, Sendable {
        var items: [Item]
        var hasMore: Bool
        var history: String?
        var covered: Int?
        var clearFloorSeq: Int? = nil
    }

    private struct DuplicateUserKey: Hashable, Sendable {
        let seq: Int
        let part: Int
        let clientMsgID: String
    }

    /// What of a chat may be cached: its committed part only. While a live synthetic projection inflates `covered`
    /// past persisted history (`committedToSeq`), the items past the watermark are left out and the cursor stays at
    /// it, so a restart reads that tail again instead of restoring a projection the persisted lines have since
    /// replaced.
    static func committedSnapshot(
        items: [Item], hasMore: Bool, history: String?, covered: Int?,
        committedToSeq: Int?, clearFloorSeq: Int? = nil
    ) -> Snapshot {
        let maxEnd = items.lazy.map { max($0.seq, $0.fold?.throughSeq ?? $0.seq) }.max() ?? 0
        let upper = max(covered ?? 0, maxEnd)
        guard let committed = committedToSeq, committed >= 0, committed < upper else {
            return Snapshot(items: items, hasMore: hasMore, history: history, covered: covered, clearFloorSeq: clearFloorSeq)
        }
        // Any fold spanning across `safeCovered` (including a plan-bearing fold whose `retainedFromSeq` sits below the
        // watermark while `seq` or `throughSeq` exceeds it) carries uncommitted steps; drop it and pull the safe cursor
        // back before its start until no remaining fold straddles the boundary.
        let floor = clearFloorSeq ?? 0
        var safeCovered = committed
        while true {
            var nextCovered = safeCovered
            for item in items {
                let itemStart = min(item.seq, item.foldStartSeq)
                let itemEnd = max(item.seq, item.fold?.throughSeq ?? item.seq)
                if itemStart <= safeCovered && itemEnd > safeCovered {
                    nextCovered = min(nextCovered, max(floor, itemStart - 1))
                }
            }
            if nextCovered == safeCovered { break }
            safeCovered = nextCovered
        }
        let kept = items.filter { item in
            let itemStart = min(item.seq, item.foldStartSeq)
            let itemEnd = max(item.seq, item.fold?.throughSeq ?? item.seq)
            return itemStart <= safeCovered && itemEnd <= safeCovered
        }
        return Snapshot(
            items: kept,
            hasMore: hasMore,
            history: history,
            covered: safeCovered,
            clearFloorSeq: clearFloorSeq
        )
    }

    /// Repairs a cache an older build wrote with a stale synthetic projection beside the persisted copy of the same
    /// user message: two user items at one seq and block with the same non-empty `client_msg_id` but different ids.
    /// Which copy is current cannot be told offline, so the cache is cut before the first such seq and the cursor
    /// moved back to it: the catch-up read after restore brings that tail back from the hub. Messages with different
    /// client ids, other blocks of a line and anything else are kept.
    static func withoutDuplicateUserProjections(
        items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int? = nil
    ) -> Snapshot? {
        var seen: [DuplicateUserKey: String] = [:]
        var cut: Int?
        for item in items {
            guard item.role == "user", let clientID = item.clientMsgID, !clientID.isEmpty else { continue }
            let key = DuplicateUserKey(seq: item.seq, part: item.part, clientMsgID: clientID)
            if let first = seen[key] {
                if first != item.id {
                    cut = cut.map { min($0, item.seq) } ?? item.seq
                }
            } else {
                seen[key] = item.id
            }
        }
        guard let at = cut else {
            return Snapshot(items: items, hasMore: hasMore, history: history, covered: covered, clearFloorSeq: clearFloorSeq)
        }
        let kept = items.filter { $0.seq < at }
        if kept.isEmpty {
            guard let floor = clearFloorSeq else { return nil }
            let floorCovered = min(covered ?? floor, max(floor, at - 1))
            return Snapshot(items: [], hasMore: hasMore, history: history, covered: floorCovered, clearFloorSeq: floor)
        }
        let currentCovered = covered ?? (items.last?.seq ?? 0)
        let nextCovered = min(currentCovered, max(0, at - 1))
        return Snapshot(items: kept, hasMore: hasMore, history: history, covered: nextCovered, clearFloorSeq: clearFloorSeq)
    }

    private static func committedEntry(_ entry: Entry, committedToSeq: Int?) -> Entry {
        let snap = committedSnapshot(
            items: entry.items, hasMore: entry.hasMore, history: entry.history,
            covered: entry.covered, committedToSeq: committedToSeq, clearFloorSeq: entry.clearFloorSeq
        )
        return Entry(items: snap.items, hasMore: snap.hasMore, history: snap.history,
                     covered: snap.covered, clearFloorSeq: snap.clearFloorSeq)
    }

    private static func repaired(_ entry: Entry) -> Entry? {
        guard let clean = withoutDuplicateUserProjections(
            items: entry.items, hasMore: entry.hasMore, history: entry.history,
            covered: entry.covered, clearFloorSeq: entry.clearFloorSeq
        ) else { return nil }
        return Entry(items: clean.items, hasMore: clean.hasMore, history: clean.history,
                     covered: clean.covered, clearFloorSeq: clean.clearFloorSeq)
    }

    private struct PendingWrite: Sendable {
        let id: UUID
        let entry: Entry
        let committedToSeq: Int?

        var snapshot: Entry {
            ChatCache.windowEntry(ChatCache.committedEntry(entry, committedToSeq: committedToSeq))
        }
    }

    private struct Removal: Sendable {
        let root: URL?
        let group: String
        let key: SessionKey?

        func matches(_ location: CacheLocation) -> Bool {
            root == location.root && group == location.key.group && (key == nil || key == location.key)
        }
    }

    private struct Pending: Sendable {
        var writes: [CacheLocation: PendingWrite] = [:]
        var removals: [UUID: Removal] = [:]
    }
    private static let pending = OSAllocatedUnfairLock(initialState: Pending())

    /// Keep the latest submitted value for a chat that reopens before its write reaches disk. Queued work carries
    /// only the location and id, so superseded snapshots do not pile up behind a slow write.
    @MainActor
    static func queueSave(_ key: SessionKey, items: [Item], hasMore: Bool, history: String?, covered: Int?,
                          committedToSeq: Int? = nil, clearFloorSeq: Int? = nil, in root: URL?) {
        let location = CacheLocation(key: key, root: root)
        let id = UUID()
        let entry = Entry(items: items, hasMore: hasMore, history: history, covered: covered, clearFloorSeq: clearFloorSeq)
        pending.withLock { $0.writes[location] = PendingWrite(id: id, entry: entry, committedToSeq: committedToSeq) }
        CacheWrites.enqueue {
            guard let write = pending.withLock({ $0.writes[location] }), write.id == id else { return }
            let entry = write.snapshot
            if entry.items.isEmpty && entry.clearFloorSeq == nil {
                remove(key, in: root)
            } else {
                save(key, items: entry.items, hasMore: entry.hasMore, history: entry.history, covered: entry.covered,
                     clearFloorSeq: entry.clearFloorSeq, in: root)
            }
            pending.withLock {
                if $0.writes[location]?.id == id { $0.writes[location] = nil }
            }
        }
    }

    /// Order deletions after submitted writes and hide the old file from a chat opened while deletion is queued.
    @MainActor
    static func queueRemoval(group: String, key: SessionKey? = nil, in root: URL?) {
        let id = UUID()
        let removal = Removal(root: root, group: group, key: key)
        pending.withLock {
            $0.removals[id] = removal
            $0.writes = $0.writes.filter { !removal.matches($0.key) }
        }
        CacheWrites.enqueue {
            if let key { remove(key, in: root) } else { removeGroup(group, in: root) }
            _ = pending.withLock { $0.removals.removeValue(forKey: id) }
        }
    }

    /// Maximum items kept in a session's continuous tail window (Web parity: 2,000).
    static let maxWindowItems = 2000

    /// One session's bounded contiguous tail window: trims only from the oldest end, keeping whole transcript lines,
    /// and reports whether anything was dropped so `hasMore` stays true.
    static func continuousWindow(_ items: [Item], limit: Int = maxWindowItems) -> (items: [Item], trimmed: Bool) {
        guard items.count > limit, limit > 0 else { return (items, false) }
        var start = items.count - limit
        while start < items.count && start > 0 && items[start].seq == items[start - 1].seq { start += 1 }
        guard start > 0 && start < items.count else { return (items, false) }
        return (Array(items[start...]), true)
    }

    private static func windowEntry(_ entry: Entry) -> Entry {
        let current = entry.clearFloorSeq.map { floor in entry.items.filter { $0.seq > floor } } ?? entry.items
        let (items, trimmed) = continuousWindow(current)
        return Entry(items: items, hasMore: entry.hasMore || trimmed,
                     history: entry.history, covered: entry.covered, clearFloorSeq: entry.clearFloorSeq)
    }

    /// Whether a cache file (or queued write not yet removed) exists on disk for `key`, even when `load` returns `nil`
    /// after repairing a legacy corrupt file.
    static func hasCacheFile(_ key: SessionKey, in root: URL? = nil) -> Bool {
        let location = CacheLocation(key: key, root: root)
        let (hasWrite, removing) = pending.withLock {
            ($0.writes[location] != nil, $0.removals.values.contains { $0.matches(location) })
        }
        if hasWrite { return true }
        guard !removing, let url = url(key, in: root) else { return false }
        return FileManager.default.fileExists(atPath: url.path)
    }

    static func load(_ key: SessionKey, in root: URL? = nil) -> (items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?)? {
        let location = CacheLocation(key: key, root: root)
        let (queued, removing) = pending.withLock {
            ($0.writes[location], $0.removals.values.contains { $0.matches(location) })
        }
        if let queued {
            let entry = queued.snapshot
            guard let clean = repaired(entry) else { return nil }
            if clean.items.isEmpty, clean.clearFloorSeq == nil { return nil }
            return (clean.items, clean.hasMore, clean.history, clean.covered, clean.clearFloorSeq)
        }
        guard !removing, let url = url(key, in: root), let data = try? Data(contentsOf: url),
              let entry = try? JSON.decoder.decode(Entry.self, from: data),
              let clean = repaired(entry) else { return nil }
        if clean.items.isEmpty, clean.clearFloorSeq == nil { return nil }
        return (clean.items, clean.hasMore, clean.history, clean.covered, clean.clearFloorSeq)
    }

    static func removeAll() {
        _ = dropOlder
        guard let base = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first else { return }
        try? FileManager.default.removeItem(at: base.appending(path: folder))
    }

    static func remove(_ key: SessionKey, in root: URL? = nil) {
        guard let url = url(key, in: root) else { return }
        try? FileManager.default.removeItem(at: url)
    }

    static func save(_ key: SessionKey, items: [Item], hasMore: Bool, history: String? = nil, covered: Int? = nil,
                     committedToSeq: Int? = nil, clearFloorSeq: Int? = nil, in root: URL? = nil) {
        let committed = committedSnapshot(
            items: items, hasMore: hasMore, history: history, covered: covered,
            committedToSeq: committedToSeq, clearFloorSeq: clearFloorSeq
        )
        guard let url = url(key, in: root) else { return }
        guard !committed.items.isEmpty || committed.clearFloorSeq != nil else {
            if committedToSeq != nil { remove(key, in: root) }
            return
        }
        let safe = committed.items.map { item in
            var copy = item
            if item.role == "assistant", let text = item.text { copy.text = AssistantCardText.forPersistentCache(text) }
            if let views = item.toolViews { copy.toolViews = views.filter(\.allowsPersistentCache) }
            if let views = item.fold?.toolViews { copy.fold?.toolViews = views.filter { $0.view.allowsPersistentCache } }
            return copy
        }
        var entry = Entry(items: safe, hasMore: committed.hasMore, history: committed.history,
                          covered: committed.covered, clearFloorSeq: committed.clearFloorSeq)
        guard var data = try? CacheWrites.encoder.encode(entry) else { return }
        if data.count > maxBytes { // screenshots make turns huge: keep the words, drop the pictures
            entry.items = safe.filter { $0.kind != .image }
            guard let slim = try? CacheWrites.encoder.encode(entry) else { return }
            data = slim
        }
        if data.count > maxBytes, !entry.items.isEmpty {
            // Still over budget: trim only from the oldest end, keeping whole lines, and keep paging available.
            let items = entry.items
            func alignedStart(_ raw: Int) -> Int {
                var start = max(0, min(raw, items.count))
                while start < items.count && start > 0 && items[start].seq == items[start - 1].seq { start += 1 }
                return start
            }
            var low = 1, high = items.count, best: (items: [Item], data: Data)?
            while low <= high {
                let mid = (low + high) / 2
                let start = alignedStart(mid)
                guard start < items.count else { high = mid - 1; continue }
                var probe = entry
                probe.items = Array(items[start...])
                if let encoded = try? CacheWrites.encoder.encode(probe), encoded.count <= maxBytes {
                    best = (probe.items, encoded)
                    high = mid - 1
                } else {
                    low = mid + 1
                }
            }
            if let best {
                entry.items = best.items
                entry.hasMore = entry.hasMore || best.items.count < items.count
                data = best.data
            }
        }
        CacheWrites.writeIfChanged(data, to: url)
    }

    /// Items from the `turns`-th last user question on; automatic prompts do not consume the budget (never half a transcript line: what a page before
    /// its first seq would bring back leaves out the rest of that line).
    static func tail(_ items: [Item], turns: Int) -> [Item] {
        var seen = 0
        var start = 0
        for i in items.indices.reversed() where items[i].role == "user" && items[i].kind == .text
            && items[i].queued != true && items[i].wake != true && Injected.of(items[i]) == nil {
            seen += 1
            if seen == turns { start = i; break }
        }
        guard start > 0 else { return items }
        var launches: [String: Int] = [:]
        var question = 0
        for i in items.indices {
            let item = items[i]
            if item.isUserInput, item.queued != true, Injected.of(item) == nil { question = i }
            if item.kind == .toolUse, item.toolName == "Agent" || item.toolName == "Task", let id = item.toolUseID {
                launches[id] = question
            }
        }
        var i = items.count - 1
        while i >= start {
            let item = items[i]
            if item.task?.kind == "agent", let call = item.toolUseID ?? item.task?.toolUseID, let launch = launches[call] {
                start = min(start, launch)
            }
            i -= 1
        }
        while start > 0 && items[start - 1].seq == items[start].seq { start -= 1 }
        return Array(items[start...])
    }
}

/// The live choices that affect follow-up delivery. Even an omitted steer is part of the hub's receipt.
nonisolated struct FollowUpDelivery: Hashable, Codable, Sendable {
    let steer: Bool?
    let launcher: String?
    let model: String?
}

/// A message on its way: shown at once, the request runs in the background.
nonisolated struct PendingMessage: Identifiable, Hashable, Codable, Sendable {
    /// waiting: no network or no hub; it goes by itself once the app is connected and caught up (AppModel.flushOutbox).
    enum State: Hashable, Codable, Sendable { case sending, sent, failed, waiting }
    /// An Agent hand-off's filing intent, restored with the outbox so delivery after an app relaunch still files the item.
    struct InboxHandOff: Hashable, Codable, Sendable {
        let itemID: String
        let manager: String?
        /// The inbox the item came from; its Agent can be on another hub. The pairing survives regrouping.
        var sourceGroup: String? = nil
        var sourcePairing: String? = nil
        var filed = false
    }
    var id = UUID() {
        didSet { if id != oldValue { delivery = nil } }
    }
    var text: String
    var images: [ImagePayload]
    var state: State = .sending
    /// Why the last send failed, kept with the message so a caller waiting through outbox retries can show the reason.
    var failure: String?
    /// The hub's structured refusal (`shell_waiting`), kept so only messages that start definitely refused can be resent.
    var failureCode: String?
    var inboxHandOff: InboxHandOff?
    /// When it was written, in whole seconds (it survives the outbox's JSON as it is); nil in outboxes saved before this
    /// was kept.
    var createdAt: Date? = Date(timeIntervalSince1970: Date().timeIntervalSince1970.rounded(.down))
    /// The send broke off while the message was being typed (delivered: unknown): it may be on the computer. A resend
    /// the user asks for goes with a new id, or the hub would answer it from the first one.
    var mayHaveArrived: Bool?
    /// The hub refused it with nothing typed (delivered: none: a draft in the computer's input box, a dialog…) and
    /// answers its id with that refusal from then on: Resend and Clear and Send go with a new id (#6425).
    var refused: Bool?
    /// When its sends started coming back waiting while its group's link was up (AppModel.settleSend, `OutboxWait`);
    /// in memory only: a relaunch starts the run again.
    var stalledSince: Date?
    /// How the app wrote it when the user did not type it (a card's button): sent with it, so it never counts as the
    /// user's own words for a secret hand-off's Always rule.
    var via: APIClient.MessageVia?
    /// It was written while the agent worked (the composer's queue mode): the queue strip draws it, not the chat
    /// (`QueuePlacement`, #1461). nil for one written while the agent was idle, and in outboxes saved before this.
    var queuedMode: Bool?
    /// The composer's choice, subject to live guards until the first dispatch.
    var steer: Bool?
    /// Absent until dispatch. A new ID after refusal gets its own decision.
    var delivery: FollowUpDelivery?
    /// The latest effort choice seen while this message waited. Kept across app and node restarts.
    var requiredEffort: String?
    /// In-place edit branch group returned by Phase-1 rewind (`edit_group_id`, #18238). Preserved across retries.
    var editGroupID: String? = nil
    /// Source item ID whose images the server reuses on an in-place edit (`reuse_images_from_item_id`, #18238).
    var reuseImagesFromItemID: String? = nil
    /// Draft text to clear in a terminal Claude input box on Phase-2 send or retry (`clear_draft`, #18238).
    var editClearDraft: String? = nil
    /// Serialized `PersonaAgentSwitch.SwitchSendIntent` captured at send time (`planSend`); optional for older outbox entries.
    var switchIntent: Data? = nil
    /// Waiting locally while a pending engine switch write or complete-row reconciliation settles (`.waitForSwitch`).
    var waitsForSwitch: Bool? = nil
    /// Persisted once the handoff send has been dispatched to the Hub so reconnect/relaunch checks receipts before retry.
    var switchDispatched: Bool? = nil

    private enum CodingKeys: String, CodingKey {
        case id, text, images, state, failure, failureCode, inboxHandOff, createdAt, mayHaveArrived, refused, via, queuedMode, steer, delivery, requiredEffort
        case editGroupID, reuseImagesFromItemID, editClearDraft
        case switchIntent, waitsForSwitch, switchDispatched
    }

    /// Only on this phone as far as it knows: failed, or waiting for the network. Deleting it (its long press, its mark's
    /// menu) drops the bubble and its outbox entry and sends nothing (#4626). One being sent may be arriving and a sent
    /// one is the hub's: neither can be deleted.
    var onlyHere: Bool { state == .failed || state == .waiting }

    /// Comparable form: what the transcript keeps of it — the phone's image note, pasted wrappers and Claude's
    /// "[Image #21]" placeholders removed, whitespace ignored, and a context or file block read under either
    /// generation's tag name (a hub from before the rename keeps what `HubNaming.outbound` sent it).
    private static let normalized = TextMemo<String>(limit: 512)

    static func normalize(_ s: String) -> String {
        normalized(s) { s in
            var t = s.replacingOccurrences(of: #"(<\s*/?\s*)"# + HubNaming.productPattern + #"-(context|file)"#,
                                           with: "$1persona-$2", options: .regularExpression)
            for pattern in [#"<attached_images>[\s\S]*?</attached_images>"#, #"<[\\/]*pasted_content[^>]*>"#, #"\[Image #\d+\]"#, #"\s+"#] {
                t = t.replacingOccurrences(of: pattern, with: "", options: .regularExpression)
            }
            return t
        }
    }

    /// This transcript item is the message. An item the hub tied to a message (`Item.clientMsgID`) is the one with that
    /// id, whatever its role, kind or words (a rewritten text, the notice `/compact` became), and no other: two "Continue"
    /// each take their own bubble. One it tied to none: a user message that arrived after it was written (two minutes'
    /// slack for the computer's clock), with its text — when the page cut a long one, its start. An older message with
    /// the same words (a second "Continue") is not it: the bubble of one never sent stayed gone.
    static func arrived(_ p: PendingMessage, as item: Item) -> Bool {
        if let tied = tied(item, to: p.id) { return tied }
        guard item.role == "user", item.kind == .text, Injected.of(item) == nil, MessageSource.of(item) == nil else { return false }
        if let created = p.createdAt, let ts = item.ts, ts < created.addingTimeInterval(-120) { return false }
        guard item.fullSize != nil else { return same(item.text ?? "", p.text) }
        let start = normalize(item.cutText), whole = normalize(p.text)
        return start.count >= 8 && whole.hasPrefix(start)
    }

    /// Whether the hub says this item came from the message with this id; nil when it says nothing (older hubs, or
    /// the node could not tie it) and only the words can tell. The app sends `uuidString` (upper case): compared
    /// ignoring case.
    static func tied(_ item: Item, to id: UUID) -> Bool? {
        item.clientMsgID.map { $0.caseInsensitiveCompare(id.uuidString) == .orderedSame }
    }

    /// The transcript's copy of a message sent from here (equal once normalized, or one containing the other:
    /// Claude adds placeholders and the phone adds notes). Containing only counts for longer texts: a pending "ok"
    /// was taken for any message with ok in it.
    static func same(_ a: String, _ b: String) -> Bool {
        let x = normalize(a), y = normalize(b)
        guard !x.isEmpty, !y.isEmpty else { return false }
        return x == y || (min(x.count, y.count) >= 8 && (x.contains(y) || y.contains(x)))
    }
}

nonisolated private extension Character {
    var isCJK: Bool {
        guard let v = unicodeScalars.first?.value else { return false }
        return (0x2E80...0x9FFF).contains(v) || (0xF900...0xFAFF).contains(v) || (0xFF00...0xFFEF).contains(v) || (0x3000...0x303F).contains(v)
    }
}
