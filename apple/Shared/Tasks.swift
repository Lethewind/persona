import Foundation
import PersonaWire

// Tasks dispatched from an assistant conversation (docs/assistant/unified-entry.md, #930): a plan the assistant handed the user,
// the todos it opened (one per task), and the items the hub inserted into the conversation (its feed). The hub's
// shapes are in docs/protocol/protocol.md「Tasks and the chat feed」.

/// A to-do another one waits for before its Agent starts, as the hub reads it (`assistantwire.PlanTaskPrerequisite`,
/// #25039): its title (empty when the reader may not see it) and whether it is done.
nonisolated struct TodoPrerequisite: Codable, Hashable, Sendable {
    var todoID: String
    var title: String?
    var done: Bool

    enum CodingKeys: String, CodingKey {
        case todoID = "todo_id", title, done
    }

    init(todoID: String, title: String? = nil, done: Bool = false) {
        self.todoID = todoID
        self.title = title
        self.done = done
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        todoID = try c.decode(String.self, forKey: .todoID)
        title = try c.decodeIfPresent(String.self, forKey: .title)
        done = (try? c.decodeIfPresent(Bool.self, forKey: .done)) ?? false
    }
}

/// One task of a plan, as the assistant proposed it (and the user may have edited it).
nonisolated struct PlanTask: Codable, Hashable, Sendable {
    var title: String
    var prompt: String
    var machine: String
    var cwd: String
    var launcher: String?
    var model: String?
    var effort: String?
    var permission: String?
    /// Read-only permission deferral metadata returned when a batch plan partially starts.
    var permissionDeferred: Bool? = nil
    var permissionConfirmation: TaskPermissionPreview? = nil
    var nativePermission: String? = nil
    /// Claude Code's ultracode for this task (#12): the assistant's choice; on start, true / false replaces it and left
    /// out keeps it (PlanUltracode.swift).
    var ultracode: Bool?
    var readonly: Bool?
    var why: String?
    /// Set once started: the todo the task is, and why its agent did not start.
    var todoID: String?
    /// The hub's to-do write high-water mark when this task acquired `todoID`; nil on an older hub or persisted plan.
    var todoWriteSeq: UInt64?
    var error: String?
    nonisolated struct Queue: Decodable, Hashable, Sendable {
        var key: String?
        var reason: String
    }
    /// Hub-owned start queue. It is read on the card and omitted from plan edits.
    var queue: Queue?
    /// The to-dos this task waits for before its Agent starts (`after`), and the hub's read of them with their titles
    /// and whether each is done (`prerequisites`, #25039). Read-only like `queue`: plan edits never send them back.
    var after: [String]?
    var prerequisites: [TodoPrerequisite]?
    /// The coded start failure, its startup-question arguments, and the first launcher the hub suggests instead.
    /// Read-only like `brief`: plan edits never send these back.
    var errorCode: String?
    var errorArgs: [String: String]?
    var retryWith: [String]?
    /// The existing to-do this plan carries on, if any. Read-only.
    var continues: String?
    /// What the task will be held to, shown on the plan card before Start (docs/assistant/unified-entry.md "Briefs").
    /// Read-only: it is never sent back (`encode(to:)` leaves it out), and one that does not decode is as if there were none.
    var brief: TaskBrief?
    /// The scheduled task whose own run planned this, and its name (#8045): the card then offers to let it start this kind
    /// of task by itself from now on. Every task of such a plan carries the same; read-only, never sent back.
    var schedule: String?
    var scheduleTitle: String?
    /// The Agent preset the assistant chose, resolved when this task starts.
    var tier: String?
    /// True when this planned task was skipped because existing work already covers it (#21809). Read-only.
    var skipped: Bool?
    /// Attribution to the existing to-do covering this skipped or reconciled task (#21809). Read-only.
    var coveredBy: PlanTaskCoveredBy?

    nonisolated struct Dispatch: Decodable, Hashable, Sendable {
        var quotaNote: String?
        var tier: String?
        var launcher: String?

        enum CodingKeys: String, CodingKey {
            case quotaNote = "quota_note", tier, launcher
        }
    }

    /// The hub's launch snapshot, available before the resulting Agent appears. Read-only, like dispatch.
    nonisolated struct ResolvedLaunch: Decodable, Hashable, Sendable {
        var preset: String?
        var presetDisplayName: String?
        var agent: String?
        var runtime: String?
        var launcher: String?

        enum CodingKeys: String, CodingKey {
            case preset, agent, runtime
            case presetDisplayName = "preset_display_name", launcher = "legacy_launcher"
        }
    }

    /// Read-only role pipeline spec proposed by the assistant (#35771).
    nonisolated struct RolePipelineSpec: Decodable, Hashable, Sendable {
        nonisolated struct Stage: Decodable, Hashable, Sendable {
            var kind: RolePipelineStageKind?
            var role: CollaborationRoleSlug?
        }
        var enabled: Bool
        var stages: [Stage]?

        var summaryText: String {
            guard enabled else { return "" }
            if let stages, !stages.isEmpty {
                let parts = stages.compactMap { stage -> String? in
                    if let kind = stage.kind {
                        if case .unknown(let raw) = kind {
                            let role = stage.role?.rawValue.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                            if !role.isEmpty { return role }
                            let fallback = raw.trimmingCharacters(in: .whitespacesAndNewlines)
                            return fallback.isEmpty ? nil : fallback
                        }
                        return kind.displayName
                    }
                    let r = stage.role?.rawValue.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                    return r.isEmpty ? nil : r
                }
                if !parts.isEmpty { return parts.joined(separator: " › ") }
            }
            return [
                RolePipelineStageKind.investigate.displayName,
                RolePipelineStageKind.implement.displayName,
                RolePipelineStageKind.review.displayName,
            ].joined(separator: " › ")
        }
    }

    var dispatch: Dispatch?
    var resolved: ResolvedLaunch?
    var rolePipeline: RolePipelineSpec?

    enum CodingKeys: String, CodingKey {
        case title, prompt, machine, cwd, launcher, model, effort, permission, ultracode, readonly, why, error, queue, brief, schedule, dispatch, skipped
        case after, prerequisites, resolved
        case todoID = "todo_id", todoWriteSeq = "todo_write_seq", scheduleTitle = "schedule_title", tier, continues, errorCode = "error_code", errorArgs = "error_args", retryWith = "retry_with", coveredBy = "covered_by"
        case permissionDeferred = "permission_deferred", permissionConfirmation = "permission_confirmation", nativePermission = "native_permission"
        case rolePipeline = "role_pipeline"
    }

    init(title: String, prompt: String, machine: String, cwd: String, launcher: String? = nil, model: String? = nil,
         permission: String? = nil, ultracode: Bool? = nil, readonly: Bool? = nil, why: String? = nil, todoID: String? = nil,
         error: String? = nil, errorCode: String? = nil, errorArgs: [String: String]? = nil, retryWith: [String]? = nil,
         brief: TaskBrief? = nil, schedule: String? = nil, scheduleTitle: String? = nil, tier: String? = nil,
         effort: String? = nil, skipped: Bool? = nil, coveredBy: PlanTaskCoveredBy? = nil, todoWriteSeq: UInt64? = nil,
         permissionDeferred: Bool? = nil, permissionConfirmation: TaskPermissionPreview? = nil, nativePermission: String? = nil) {
        self.title = title
        self.prompt = prompt
        self.machine = machine
        self.cwd = cwd
        self.launcher = launcher
        self.model = model
        self.effort = effort
        self.permission = permission
        self.permissionDeferred = permissionDeferred
        self.permissionConfirmation = permissionConfirmation
        self.nativePermission = nativePermission
        self.ultracode = ultracode
        self.readonly = readonly
        self.why = why
        self.todoID = todoID
        self.todoWriteSeq = todoWriteSeq
        self.error = error
        self.errorCode = errorCode
        self.errorArgs = errorArgs
        self.retryWith = retryWith
        self.brief = brief
        self.schedule = schedule
        self.scheduleTitle = scheduleTitle
        self.tier = tier
        self.skipped = skipped
        self.coveredBy = coveredBy
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        title = try c.decode(String.self, forKey: .title)
        prompt = try c.decode(String.self, forKey: .prompt)
        machine = try c.decode(String.self, forKey: .machine)
        cwd = try c.decode(String.self, forKey: .cwd)
        launcher = try c.decodeIfPresent(String.self, forKey: .launcher)
        model = try c.decodeIfPresent(String.self, forKey: .model)
        effort = try c.decodeIfPresent(String.self, forKey: .effort)
        permission = try c.decodeIfPresent(String.self, forKey: .permission)
        permissionDeferred = (try? c.decodeIfPresent(Bool.self, forKey: .permissionDeferred)) ?? nil
        permissionConfirmation = (try? c.decodeIfPresent(TaskPermissionPreview.self, forKey: .permissionConfirmation)) ?? nil
        nativePermission = (try? c.decodeIfPresent(String.self, forKey: .nativePermission)) ?? nil
        ultracode = try c.decodeIfPresent(Bool.self, forKey: .ultracode)
        readonly = try c.decodeIfPresent(Bool.self, forKey: .readonly)
        why = try c.decodeIfPresent(String.self, forKey: .why)
        todoID = try c.decodeIfPresent(String.self, forKey: .todoID)
        todoWriteSeq = try c.decodeIfPresent(UInt64.self, forKey: .todoWriteSeq)
        error = try c.decodeIfPresent(String.self, forKey: .error)
        queue = (try? c.decodeIfPresent(Queue.self, forKey: .queue)) ?? nil
        after = (try? c.decodeIfPresent([String].self, forKey: .after)) ?? nil
        prerequisites = (try? c.decodeIfPresent([TodoPrerequisite].self, forKey: .prerequisites)) ?? nil
        errorCode = (try? c.decodeIfPresent(String.self, forKey: .errorCode)) ?? nil
        errorArgs = (try? c.decodeIfPresent([String: String].self, forKey: .errorArgs)) ?? nil
        retryWith = (try? c.decodeIfPresent([String].self, forKey: .retryWith)) ?? nil
        continues = try c.decodeIfPresent(String.self, forKey: .continues)
        brief = (try? c.decodeIfPresent(TaskBrief.self, forKey: .brief)) ?? nil
        schedule = (try? c.decodeIfPresent(String.self, forKey: .schedule)).flatMap { $0?.isEmpty == false ? $0 : nil }
        scheduleTitle = (try? c.decodeIfPresent(String.self, forKey: .scheduleTitle)) ?? nil
        tier = try c.decodeIfPresent(String.self, forKey: .tier)
        skipped = (try? c.decodeIfPresent(Bool.self, forKey: .skipped)) ?? nil
        coveredBy = (try? c.decodeIfPresent(PlanTaskCoveredBy.self, forKey: .coveredBy)) ?? nil
        dispatch = try? c.decodeIfPresent(Dispatch.self, forKey: .dispatch)
        resolved = try? c.decodeIfPresent(ResolvedLaunch.self, forKey: .resolved)
        rolePipeline = (try? c.decodeIfPresent(RolePipelineSpec.self, forKey: .rolePipeline)) ?? nil
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(title, forKey: .title)
        try c.encode(prompt, forKey: .prompt)
        try c.encode(machine, forKey: .machine)
        try c.encode(cwd, forKey: .cwd)
        try c.encodeIfPresent(launcher, forKey: .launcher)
        try c.encodeIfPresent(model, forKey: .model)
        try c.encodeIfPresent(effort, forKey: .effort)
        try c.encodeIfPresent(permission, forKey: .permission)
        try c.encodeIfPresent(ultracode, forKey: .ultracode)
        try c.encodeIfPresent(readonly, forKey: .readonly)
        try c.encodeIfPresent(why, forKey: .why)
        try c.encodeIfPresent(todoID, forKey: .todoID)
        try c.encodeIfPresent(error, forKey: .error)
        try c.encodeIfPresent(tier, forKey: .tier)
    }

    var placementWait: String? { queue?.key == "pending_placement" ? queue?.reason : nil }
    var isReadOnly: Bool { readonly ?? false }
    /// Whether this planned task was settled as covered or skipped rather than dispatched (#21809).
    var isCoveredOrSkipped: Bool { skipped == true || coveredBy != nil }
    /// The directory's last part, which is how the user names a project.
    var project: String { (cwd as NSString).lastPathComponent }

    /// Canonical draft task projection for Second Opinion hashing and `draft_tasks` payloads.
    var secondOpinionDraftTask: SecondOpinionDraftTask {
        SecondOpinionDraftTask(
            title: title,
            prompt: prompt,
            machine: machine,
            cwd: cwd,
            launcher: launcher,
            model: model,
            effort: effort,
            permission: permission,
            readonly: isReadOnly
        )
    }
}

nonisolated struct TaskPlan: Codable, Hashable, Identifiable, Sendable {
    enum State: String, Codable, Sendable {
        case open, started, dismissed, unknown
        init(from decoder: Decoder) throws {
            self = State(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
        }
    }

    var id: String
    var conversation: String
    var tasks: [PlanTask]
    var state: State
    var createdAt: Date?
    var updatedAt: Date?
    /// A standing rule the hub suggests on this open plan (#4929, #5802): the owner started this kind three times. Filled
    /// in where the plan is read, never stored with it; a hub from before sends none.
    var suggestion: TodoDecisionRuleSuggestion?
    /// The space of the conversation that made it ("health", a domain space's slug; nil: the assistant's own). Main's
    /// Needs You lists every open plan but Health's, which stay in Health. A hub from before sends none.
    var space: String?
    /// Why an open plan waits and which tasks have a useful trust rule to remember (#17853); nil from an older hub.
    var start: PlanStartView?

    enum CodingKeys: String, CodingKey {
        case id, conversation, tasks, state, suggestion, space, start
        case createdAt = "created_at", updatedAt = "updated_at"
    }

    /// Compatibility baseline: the existing card keeps offering the rule until it reads the server's start projection.
    /// A current hub offers it only for ordinary start authorization with at least one uncovered writable task.
    var startRememberOffered: Bool {
        guard let start else { return true }
        return start.reason == .startAuthorization && start.remember?.isEmpty == false
    }

    /// A refreshed plan's withdrawn offer also withdraws an older local tick before Start sends it.
    func rememberStart(_ selected: Bool) -> Bool { selected && startRememberOffered }

    static let permissionPreviewFeature = "permissions.task-plan-preview"

    var hasDeferredTasks: Bool { state == .started && tasks.contains { $0.permissionDeferred == true } }
    var isPendingStart: Bool { state == .open || hasDeferredTasks }
    var pendingTaskCount: Int { hasDeferredTasks ? tasks.filter { $0.permissionDeferred == true }.count : tasks.count }

    /// The plan with no rule suggested on it: once the suggestion was answered or is gone.
    var withoutSuggestion: TaskPlan {
        var plan = self
        plan.suggestion = nil
        return plan
    }

    /// The scheduled task whose own run planned this (#8045), with its name as the hub gives it ("" when none), when the
    /// card can offer to let it start this kind by itself: a task in it changes files (read-only ones start without
    /// asking anyway, as Start These Directly has nothing to remember for them). Nil for every other plan.
    var grantableSchedule: (id: String, title: String)? {
        guard let task = tasks.first(where: { $0.schedule != nil }), let id = task.schedule,
              tasks.contains(where: { !$0.isReadOnly }) else { return nil }
        return (id, task.scheduleTitle?.trimmingCharacters(in: .whitespacesAndNewlines) ?? "")
    }
}

nonisolated extension TaskPlan {
    /// As the synthesized decoder, but a suggestion in a shape this build does not know is read as none: the plan stays.
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.init(id: try c.decode(String.self, forKey: .id),
                  conversation: try c.decode(String.self, forKey: .conversation),
                  tasks: try c.decode([PlanTask].self, forKey: .tasks),
                  state: try c.decode(State.self, forKey: .state),
                  createdAt: try c.decodeIfPresent(Date.self, forKey: .createdAt),
                  updatedAt: try c.decodeIfPresent(Date.self, forKey: .updatedAt),
                  suggestion: (try? c.decodeIfPresent(TodoDecisionRuleSuggestion.self, forKey: .suggestion)) ?? nil,
                  space: try c.decodeIfPresent(String.self, forKey: .space),
                  start: try c.decodeIfPresent(PlanStartView.self, forKey: .start))
    }
}

/// User-facing refusal from `POST /api/v1/task-plans/{id}/start` when overlapping work is already tracked
/// (HTTP 409, `code: "plan_overlap"`). Keeps the hub's localized plain-language message and resolves a navigable target
/// from `todo_id` or `todo_url`.
nonisolated struct PlanOverlapNotice: Equatable, Sendable {
    var message: String
    var todoID: String?
    var todoTitle: String?
    var todoURL: URL?

    var hasTarget: Bool { todoID != nil || todoURL != nil }

    init?(error: APIError) {
        guard error.code == "plan_overlap" else { return nil }
        let rawMessage = (error.userMessage ?? error.message).trimmingCharacters(in: .whitespacesAndNewlines)
        let fallback = error.localizedDescription.trimmingCharacters(in: .whitespacesAndNewlines)
        self.message = rawMessage.isEmpty ? fallback : rawMessage

        let explicitID = error.fields["todo_id"]?.trimmingCharacters(in: .whitespacesAndNewlines)
        let title = error.fields["todo_title"]?.trimmingCharacters(in: .whitespacesAndNewlines)
        let rawURL = error.fields["todo_url"]?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        self.todoTitle = title?.isEmpty == false ? title : nil

        let parsed = Self.parseTarget(todoID: explicitID, rawURL: rawURL)
        self.todoID = parsed.todoID
        self.todoURL = parsed.url
    }

    init(message: String, todoID: String? = nil, todoTitle: String? = nil, todoURL: URL? = nil) {
        let trimmedID = todoID?.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedTitle = todoTitle?.trimmingCharacters(in: .whitespacesAndNewlines)
        self.message = message
        self.todoID = trimmedID?.isEmpty == false ? trimmedID : nil
        self.todoTitle = trimmedTitle?.isEmpty == false ? trimmedTitle : nil
        self.todoURL = todoURL
    }

    /// Resolves a native to-do ID first (`todo_id`, then `/todos/<id>`, `/todos?id=…`, `persona://…` or
    /// `http(s)://…/todos/<id>`), keeping a safe `http(s)` URL fallback for links that do not resolve directly.
    static func parseTarget(todoID explicitID: String?, rawURL: String) -> (todoID: String?, url: URL?) {
        let trimmedURL = rawURL.trimmingCharacters(in: .whitespacesAndNewlines)
        let safeHTTPURL: URL? = {
            guard !trimmedURL.isEmpty, let url = URL(string: trimmedURL),
                  let scheme = url.scheme?.lowercased(), scheme == "http" || scheme == "https",
                  let host = url.host, !host.isEmpty else { return nil }
            return url
        }()
        if let id = explicitID?.trimmingCharacters(in: .whitespacesAndNewlines), !id.isEmpty {
            return (id, safeHTTPURL)
        }
        guard !trimmedURL.isEmpty else { return (nil, nil) }
        if trimmedURL.hasPrefix("/"), !trimmedURL.hasPrefix("//"),
           let comps = URLComponents(string: trimmedURL), comps.scheme == nil, comps.host == nil,
           let id = todoID(fromPath: comps.percentEncodedPath, query: comps.queryItems ?? []) {
            return (id, nil)
        }
        guard let url = URL(string: trimmedURL) else { return (nil, nil) }
        if let (page, _) = HubPageLink.appPage(url), case .todo(let id) = page, !id.isEmpty {
            return (id, nil)
        }
        if let safeHTTPURL, let comps = URLComponents(url: safeHTTPURL, resolvingAgainstBaseURL: false) {
            if let id = todoID(fromPath: comps.percentEncodedPath, query: comps.queryItems ?? []) {
                return (id, safeHTTPURL)
            }
            return (nil, safeHTTPURL)
        }
        return (nil, nil)
    }

    private static func todoID(fromPath encodedPath: String, query: [URLQueryItem]) -> String? {
        let parts = encodedPath.split(separator: "/", omittingEmptySubsequences: true).map(String.init)
        let decoded = parts.map { $0.removingPercentEncoding }
        guard !decoded.contains(nil) else { return nil }
        let segments = decoded.compactMap { $0 }
        if case .todo(let id)? = HubPageLink.page(path: segments, query: query), !id.isEmpty {
            return id
        }
        if segments.count >= 2, segments[segments.count - 2] == "todos" {
            let candidate = segments[segments.count - 1].trimmingCharacters(in: .whitespacesAndNewlines)
            if !candidate.isEmpty { return candidate }
        }
        return nil
    }
}

/// How an interrupted receipt's task was dealt with, as the hub worked it out (#3834; docs/protocol/protocol.md
/// "Tasks and the chat feed").
nonisolated enum InterruptResolution: String, Codable, Hashable, Sendable {
    case pending, cancelled, rerouted, resumed, accepted, done
}

/// Interruptions with the same cause in one chat within ten minutes, as their first receipt carries them (#3834).
nonisolated struct InterruptBatch: Codable, Hashable, Sendable {
    struct Entry: Codable, Hashable, Sendable {
        var receipt: String
        var todoID: String
        var title: String
        var resolution: String
        enum CodingKeys: String, CodingKey { case receipt, todoID = "todo_id", title, resolution }
        /// A resolution this build doesn't know reads as handled, not as pending.
        var resolved: InterruptResolution { InterruptResolution(rawValue: resolution) ?? .done }
    }
    var cause: String
    var machine: String?
    var total: Int
    var pending: Int
    var resolved: Int
    var tasks: [Entry]
}

/// How the chat draws an interrupted receipt: `hidden` inside its batch's head, `batch` the head of several,
/// `resolved` one dealt with (a grey line), `pending` still to deal with (the red card).
nonisolated enum InterruptLook: Equatable, Sendable {
    case hidden
    case batch(InterruptBatch)
    case resolved(InterruptResolution)
    case pending
}

/// An item the hub inserted into an assistant conversation; drawn among the transcript's lines by `at`.
nonisolated struct FeedItem: Codable, Hashable, Identifiable, Sendable {
    enum Kind: String, Codable, Sendable {
        case plan, task, answered, receipt, routed, today, message, view, notice, review, report, brief, unknown
        /// A hand-off conversation's write-back to an inbox item (#5932): `ref` is the item, `body` a `HandoffCardBody`.
        case inboxSuggestion = "inbox_suggestion"
        init(from decoder: Decoder) throws {
            self = Kind(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
        }
    }

    var id: String
    var conversation: String
    var at: Date
    var kind: Kind
    /// The plan id (`plan`) or the todo id (everything else).
    var ref: String?
    /// Live task/plan items carry the hub's to-do write high-water mark; older hubs and persisted reads omit it.
    var todoWriteSeq: UInt64?
    var body: JSONValue?
    /// Item ID this feed entry is attributed after when projected inside a historical branch (`after_item_id`, #18238).
    var afterItemID: String? = nil

    enum CodingKeys: String, CodingKey {
        case id, conversation, at, kind, ref, body
        case todoWriteSeq = "todo_write_seq"
        case afterItemID = "after_item_id"
    }

    /// A plan card carries the plan in its body: drawn even when the `task_plan` event for it was missed or raced.
    var plan: TaskPlan? {
        guard case .object(let o)? = body, let p = o["plan"] else { return nil }
        return try? JSON.decoder.decode(TaskPlan.self, from: JSONEncoder().encode(p))
    }

    /// A live card's creation record; newer content comes from the feed snapshot or assistant_view event.
    var assistantView: ExtensionAssistantView? {
        guard kind == .view, case .object(let o)? = body, let view = o["view"] else { return nil }
        return try? JSON.decoder.decode(ExtensionAssistantView.self, from: JSONEncoder().encode(view))
    }

    private func string(_ key: String) -> String? {
        guard case .object(let o)? = body, case .string(let s)? = o[key] else { return nil }
        return s
    }

    /// `task`: how the main chat came to the task: `created` (started now), `active` (the Agent was running already) or
    /// `resumed` (picked up again). Anything else, or none, reads as created (the web's `feedWake`).
    var wake: String? { string("wake") }

    /// `task`: launch binding recorded by the hub before a directly started Agent has a session.
    var dispatchPreset: String? { string("preset") }
    var dispatchPresetDisplayName: String? { string("preset_display_name") }
    var dispatchAgent: String? { string("agent") }
    var dispatchRuntime: String? { string("runtime") }
    var dispatchLauncher: String? { string("launcher") }

    /// `answered`: what the card asked and the user's answer, a line each (the collapsed row).
    var question: String? { string("question") }
    var answer: String? { string("answer") }

    /// `answered`: every question of the card with the user's answer in full, newlines kept (#1231). A record from
    /// before it has only the line, which stands in; empty when there is nothing to show.
    var answeredItems: [AnsweredItem] {
        if case .object(let o)? = body, case .array(let list)? = o["items"] {
            let items = list.compactMap { v -> AnsweredItem? in
                guard case .object(let it) = v else { return nil }
                let item = AnsweredItem(question: it["question"]?.string ?? "", answer: it["answer"]?.string ?? "")
                return item.question.isEmpty && item.answer.isEmpty ? nil : item
            }
            if !items.isEmpty { return items }
        }
        let line = AnsweredItem(question: question ?? "", answer: answer ?? "")
        return line.question.isEmpty && line.answer.isEmpty ? [] : [line]
    }
    /// `receipt`: the task's title, done / failed, the agent's last words, its PR and machine.
    var title: String? { string("title") }
    var failed: Bool { string("state") == "failed" }
    /// A turn the model service cut off (#1516): not done, whatever its to-do says.
    var turnInterrupted: Bool { string("state") == "interrupted" }
    /// An interrupted receipt's raw error (the API error that cut the turn off); older hubs put it in `summary`.
    var receiptError: String? { string("error") }
    var summary: String? { string("summary") }
    /// How the chat draws an interrupted receipt, from what the hub worked out (#3834): nil from a hub before it.
    var interruptLook: InterruptLook? {
        guard kind == .receipt, turnInterrupted, let raw = string("resolution"),
              let resolution = InterruptResolution(rawValue: raw) else { return nil }
        if let group = string("group"), !group.isEmpty, group != id { return .hidden }
        if case .object(let o)? = body, let b = o["batch"],
           let data = try? JSONEncoder().encode(b), let batch = try? JSONDecoder().decode(InterruptBatch.self, from: data),
           batch.tasks.count > 1 {
            return .batch(batch)
        }
        return resolution == .pending ? .pending : .resolved(resolution)
    }
    var pr: String? { string("pr") }
    var machine: String? { string("machine") }
    /// `routed`: what the user said straight to the task; `message`: the message itself.
    var text: String? { string("text") }
    /// `notice`: a line the hub wrote in the user's language (#4305), nil when it has no words.
    var noticeText: String? {
        guard kind == .notice, let t = text?.trimmingCharacters(in: .whitespacesAndNewlines), !t.isEmpty else { return nil }
        return t
    }
    /// `message`: a message about a task with the AI twin's draft reply; `ref` is the inbox item.
    var todoID: String? { string("todo_id") }
    var source: String? { string("source") }
    var chat: String? { string("chat") }
    var sender: String? { string("sender") }
    var draft: String? { string("draft") }
    /// `message`: the hub says the reply went out from a card (`sent_at`, what it said in `sent`), or that the item was
    /// handled elsewhere first (`filed_at`, #4797): either way Send is refused, and a sent card is never filed.
    var sentAt: Date? { string("sent_at").flatMap(JSON.parseDate) }
    var sent: String? { string("sent") }
    var filedAt: Date? { sentAt == nil ? string("filed_at").flatMap(JSON.parseDate) : nil }
    /// A per-card decision; it does not file the Inbox item or stop the task's Agent.
    var dismissedAt: Date? { string("dismissed_at").flatMap(JSON.parseDate) }
    var dismissalID: String? { string("dismissal_id") }
    /// `message`, `inbox_suggestion`: the card's class and its secondary actions as the hub declares them (#24198,
    /// `CardActions`); nil from a hub before it, and for one in a shape this build cannot read.
    /// Read off the body as it is (no decoder in a card's `body`, docs/apple/performance.md P4), as `PendingCard` decodes
    /// it: a value of another shape is left out.
    var pendingCard: PendingCard? {
        guard case .object(let o)? = body, let card = o["card"]?.object else { return nil }
        let actions = card["actions"]?.array.map { list in
            list.map { v in
                PendingCardAction(key: v.object?["key"]?.string.map(PendingCardActionKey.init(rawValue:)) ?? .unknown(""),
                                  disabled: v.object?["disabled"]?.bool)
            }
        }
        return PendingCard(cardClass: card["card_class"]?.string.map(PendingCardClass.init(rawValue:)), actions: actions)
    }

    /// `review`: the supervisor's verdict (accepted / rework / needs_user / cancelled), the rework round, its note.
    var verdict: String? { string("verdict") }
    var round: Int? { if case .object(let o)? = body { o["round"]?.int } else { nil } }
    var note: String? { string("note") }
    /// `report`: what the task's agent told Persona (question / blocked / done), with its evidence and step.
    var reportKind: String? { kind == .report ? string("kind") : nil }
    var evidence: [String] {
        guard case .object(let o)? = body, let list = o["evidence"]?.array else { return [] }
        return list.compactMap { v in
            guard let s = v.string?.trimmingCharacters(in: .whitespacesAndNewlines), !s.isEmpty else { return nil }
            return s
        }
    }
    var step: Int? { if case .object(let o)? = body { o["step"]?.int } else { nil } }
    var steps: Int? { if case .object(let o)? = body { o["steps"]?.int } else { nil } }
    /// `routed`: Persona stopped the agent's turn first and then told it (agent_interrupt with then, #5112).
    var interrupted: Bool { if case .object(let o)? = body { o["interrupted"]?.bool == true } else { false } }
    /// `routed`: Persona wrote it to the task's agent (agent_send with a task, agent_interrupt's then, a rework; #1542), so
    /// it is drawn folded as Persona's (`AgentSentLine`), never as the user's bubble. What the user sent has no `from`.
    var sentByPersona: Bool { kind == .routed && string("from") == "assistant" }
    var inboxForwardStatus: String? { sentByPersona ? string("todo_forward_status") : nil }
    var inboxForwardItemID: String? { string("inbox_item") }

    /// `routed`: the hub relayed an answer of the user's to the task's agent (a decision option, a recommendation, or a
    /// reply to a card; #3804, #19825), rather than words the user typed directly to the task. Drawn as a compact
    /// expandable capsule (`AnsweredLine`), never as a right-aligned user bubble.
    var relayedAnswer: Bool { kind == .routed && string("from") != "assistant" && string("relay") == "answer" }

    /// Concise single-line label for a relayed answer (`routed` with `relay: "answer"`): uses the server's structured
    /// `answer` field when present, and falls back in a language-agnostic way for historical records that only carry the
    /// third-person prompt `text` (whose first non-empty line ends with `:` or full-width U+FF1A followed by the chosen
    /// option or reply).
    var relayedAnswerSummary: String? {
        if let structured = answer?.trimmingCharacters(in: .whitespacesAndNewlines), !structured.isEmpty {
            return structured
        }
        guard let text else { return nil }
        var first: String?
        for line in text.split(whereSeparator: \.isNewline) {
            let trimmed = line.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty else { continue }
            if let header = first {
                return header.hasSuffix(":") || header.hasSuffix("\u{FF1A}") ? trimmed : header
            }
            first = trimmed
            if !(trimmed.hasSuffix(":") || trimmed.hasSuffix("\u{FF1A}")) {
                return trimmed
            }
        }
        return first
    }

    /// Full relayed prompt text shown when a relayed-answer capsule expands; nil when absent or blank.
    var relayedAnswerDetail: String? {
        guard relayedAnswer, let trimmed = text?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        return trimmed
    }

    /// `today`: the day's card (TodayBody).
    var today: TodayBody? {
        guard kind == .today, let body, let data = try? JSON.encoder.encode(body) else { return nil }
        return try? JSON.decoder.decode(TodayBody.self, from: data)
    }

    /// "PR #901" from a pull request URL.
    var prLabel: String? {
        guard let pr, let n = pr.split(separator: "/").last, Int(n) != nil else { return nil }
        return "PR #\(n)"
    }
}

/// What Persona sent to its tasks' agents in a conversation's feed (#1542, docs/assistant/unified-entry.md "Messages to agents"):
/// each is a folded line or an exchange in the chat.
nonisolated enum SentToAgents {
    /// How long after its task's card a message of Persona's counts as the card's hand-off: agent_send with a task writes
    /// the card and, right after it, what it sent.
    static let handOff: TimeInterval = 60

    /// The hand-offs a task's feed item takes in (not drawn on their own): Persona's messages within `handOff` after their own
    /// task's item in the same conversation, from today. Nothing in the app applies this (`shown`) any more: the old task card
    /// listed them and the chat left them out, until docs/design/task-cards.md P7 removed that card, so they are drawn like any
    /// other message of Persona's. The rule stays, with its tests, for the day a card lists them again.
    static func takenIn(_ feed: [FeedItem], now: Date = .now, calendar: Calendar = .current) -> Set<String> {
        var cards: [String: [Date]] = [:]
        for item in feed where item.kind == .task && calendar.isDate(item.at, inSameDayAs: now) {
            if let ref = item.ref { cards[item.conversation + "/" + ref, default: []].append(item.at) }
        }
        guard !cards.isEmpty else { return [] }
        var out: Set<String> = []
        for item in feed where item.sentByPersona {
            guard let ref = item.ref, let ats = cards[item.conversation + "/" + ref] else { continue }
            if ats.contains(where: { $0 <= item.at && item.at.timeIntervalSince($0) <= handOff }) { out.insert(item.id) }
        }
        return out
    }

    /// The feed without the hand-offs the cards take in: what the chat draws among its lines.
    static func shown(_ feed: [FeedItem], now: Date = .now, calendar: Calendar = .current) -> [FeedItem] {
        let hidden = takenIn(feed, now: now, calendar: calendar)
        return hidden.isEmpty ? feed : feed.filter { !hidden.contains($0.id) }
    }

    /// Persona's messages to task `todo`, oldest first: what its card lists.
    static func sent(_ feed: [FeedItem], todo: String) -> [FeedItem] {
        feed.filter { $0.sentByPersona && $0.ref == todo }.sorted { ($0.at, $0.id) < ($1.at, $1.id) }
    }

    /// The first line with words in it, trimmed: what a folded message shows.
    static func firstLine(_ text: String) -> String {
        for line in text.split(whereSeparator: \.isNewline) {
            let t = line.trimmingCharacters(in: .whitespaces)
            if !t.isEmpty { return t }
        }
        return ""
    }
}

/// One question of an answered card and what the user answered (`FeedItem.answeredItems`).
nonisolated struct AnsweredItem: Hashable, Sendable {
    var question: String
    var answer: String
}

/// The Today card's content (docs/protocol/protocol.md「Tasks and the chat feed」, kind `today`), built by the hub.
nonisolated struct TodayBody: Codable, Hashable, Sendable {
    /// A task the card lists. `at` (#25119): when it got where the card lists it (done: when it finished; pending_review:
    /// when it began waiting for review; waiting: when its Agent began waiting on the owner); nil on a card made before it.
    nonisolated struct TaskRef: Codable, Hashable, Sendable {
        var id: String
        var title: String
        var at: Date?

        enum CodingKeys: String, CodingKey { case id, title, at }

        init(id: String, title: String, at: Date? = nil) {
            self.id = id
            self.title = title
            self.at = at
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(String.self, forKey: .id)
            title = (try? c.decodeIfPresent(String.self, forKey: .title)) ?? ""
            at = ((try? c.decodeIfPresent(String.self, forKey: .at)) ?? nil).flatMap(JSON.parseDate)
        }
    }
    nonisolated struct Meeting: Codable, Hashable, Sendable { var start: Date; var end: Date; var title: String }
    nonisolated struct Chat: Codable, Hashable, Sendable { var name: String; var unread: Int?; var preview: String? }
    /// One thing that did not go through overnight (#4124): `task`, a dispatched task whose agent did not start (`id` its
    /// todo); `routine`, a scheduled run that failed or was skipped (`id` the scheduled task, `ref` the run).
    nonisolated struct Failed: Codable, Hashable, Sendable {
        var kind: String
        var id: String
        var ref: String?
        var title: String
        var at: Date
        var why: String?
        var skipped: Bool?
    }

    var date: String
    var done: [TaskRef]?
    var waiting: [TaskRef]?
    /// This chat's open supervised tasks waiting for review, oldest first (#4889); only here, never also in the others.
    var pendingReview: [TaskRef]?
    var working: Int?
    var meetings: [Meeting]?
    var atMe: [Chat]?
    var unread: Int?
    /// What did not go through since yesterday 18:00, newest first: the hub's newest 8, `failedTotal` all of them. A hub
    /// before #4124 sends neither.
    var failed: [Failed]?
    var failedTotal: Int?

    enum CodingKeys: String, CodingKey {
        case date, done, waiting, working, meetings, unread, failed
        case atMe = "at_me", failedTotal = "failed_total", pendingReview = "pending_review"
    }
}

/// One to-do in a task brief's lineage; continues and superseded_by are the two directions of a hand-off (#5732).
nonisolated struct TodoLineageStep: Codable, Hashable, Identifiable, Sendable {
    var todoID: String
    var title: String?
    var agent: String?
    var machine: String?
    var sessionID: String?
    var started: Date?
    var ended: Date?
    var why: String?
    var continues: String?
    var supersededBy: String?
    var current: Bool?

    var id: String { todoID }

    enum CodingKeys: String, CodingKey {
        case title, agent, machine, started, ended, why, continues
        case todoID = "todo_id", sessionID = "session_id", supersededBy = "superseded_by", current
    }
}

/// The round of a task's owner decision (`decision_review`, docs/protocol/protocol.md): `reviewAt` is the hub's own string,
/// sent back as it came (a `Date` would lose the sub-second part and the hub would answer 409), and `dismissalID` is the
/// receipt of a Don't handle that has not been undone.
nonisolated struct DecisionReview: Codable, Hashable, Sendable {
    var reviewAt: String
    var dismissalID: String?

    enum CodingKeys: String, CodingKey { case reviewAt = "review_at", dismissalID = "dismissal_id" }
}

/// What the hub last read of one pull request (`pr_status` / `other_prs`, docs/protocol/protocol.md "Tasks and the chat feed").
nonisolated struct TodoPRStatus: Codable, Hashable, Sendable {
    var url: String
    var state: String
    var draft: Bool
    var review: String
    var checks: String
    var conflicts: Bool
    var checkedAt: String?

    enum CodingKeys: String, CodingKey {
        case url, state, draft, review, checks, conflicts
        case checkedAt = "checked_at"
    }

    init(url: String, state: String = "open", draft: Bool = false, review: String = "pending", checks: String = "none",
         conflicts: Bool = false, checkedAt: String? = nil) {
        self.url = url
        self.state = state
        self.draft = draft
        self.review = review
        self.checks = checks
        self.conflicts = conflicts
        self.checkedAt = checkedAt
    }

    /// Older or reduced fixtures may omit the optional review/check fields; use the same defaults as the memberwise init.
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        url = try c.decode(String.self, forKey: .url)
        state = try c.decodeIfPresent(String.self, forKey: .state) ?? ""
        draft = try c.decodeIfPresent(Bool.self, forKey: .draft) ?? false
        review = try c.decodeIfPresent(String.self, forKey: .review) ?? "pending"
        checks = try c.decodeIfPresent(String.self, forKey: .checks) ?? "none"
        conflicts = try c.decodeIfPresent(Bool.self, forKey: .conflicts) ?? false
        checkedAt = try c.decodeIfPresent(String.self, forKey: .checkedAt)
    }
}

/// Which strict domain owns a to-do row: Core Tasks (`/api/v1/tasks*`) or Personal To-dos
/// (`/api/v1/modules/personal-todos/items*`).
nonisolated enum TodoDomain: Equatable, Sendable {
    case task
    case personal
}

/// Core task list summary as `GET /api/v1/tasks` sends it (docs/protocol/protocol.md, TaskList).
nonisolated struct CoreTaskSummaryWire: Decodable, Sendable {
    var id: String
    var manager: String?
    var title: String?
    var phase: String?
    var updatedAt: String?
    var createdAt: String?
    var doneAt: String?
    var cancelledAt: String?
    var dueAt: String?
    var project: String?
    var priority: String?
    var quiet: Bool?
    var rolePipeline: RolePipelineSummary?
    var wait: TodoWait?
    var effectiveDirectionID: String?

    enum CodingKeys: String, CodingKey {
        case id, manager, title, phase, project, priority, quiet, wait
        case updatedAt = "updated_at", createdAt = "created_at", doneAt = "done_at"
        case cancelledAt = "cancelled_at", dueAt = "due_at", rolePipeline = "role_pipeline"
        case effectiveDirectionID = "effective_direction_id"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        manager = try? c.decodeIfPresent(String.self, forKey: .manager)
        title = try? c.decodeIfPresent(String.self, forKey: .title)
        phase = try? c.decodeIfPresent(String.self, forKey: .phase)
        updatedAt = try? c.decodeIfPresent(String.self, forKey: .updatedAt)
        createdAt = try? c.decodeIfPresent(String.self, forKey: .createdAt)
        doneAt = try? c.decodeIfPresent(String.self, forKey: .doneAt)
        cancelledAt = try? c.decodeIfPresent(String.self, forKey: .cancelledAt)
        dueAt = try? c.decodeIfPresent(String.self, forKey: .dueAt)
        project = try? c.decodeIfPresent(String.self, forKey: .project)
        priority = try? c.decodeIfPresent(String.self, forKey: .priority)
        quiet = try? c.decodeIfPresent(Bool.self, forKey: .quiet)
        rolePipeline = try? c.decodeIfPresent(RolePipelineSummary.self, forKey: .rolePipeline)
        wait = try? c.decodeIfPresent(TodoWait.self, forKey: .wait)
        effectiveDirectionID = try? c.decodeIfPresent(String.self, forKey: .effectiveDirectionID)
    }
}

nonisolated struct CoreTaskListCountsWire: Decodable, Sendable {
    var open: Int?
    var closed: Int?
    var needsYou: Int?

    enum CodingKeys: String, CodingKey { case open, closed, needsYou = "needs_you" }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        open = try? c.decodeIfPresent(Int.self, forKey: .open)
        closed = try? c.decodeIfPresent(Int.self, forKey: .closed)
        needsYou = try? c.decodeIfPresent(Int.self, forKey: .needsYou)
    }
}

nonisolated struct CoreTaskListWire: Decodable, Sendable {
    var tasks: [CoreTaskSummaryWire]
    var counts: CoreTaskListCountsWire?

    enum CodingKeys: String, CodingKey { case tasks, counts }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        tasks = try c.decode([CoreTaskSummaryWire].self, forKey: .tasks)
        counts = try? c.decodeIfPresent(CoreTaskListCountsWire.self, forKey: .counts)
    }
}

/// The narrow Core Task write receipt (`{task, still_running?}`), docs/protocol/protocol.md TaskWriteReply.
nonisolated struct CoreTaskWrittenWire: Decodable, Sendable {
    var id: String
    var manager: String?
    var title: String?
    var notes: String?
    var createdAt: String?
    var updatedAt: String?
    var doneAt: String?
    var reopenedAt: String?
    var seenAt: String?
    var cancelledAt: String?
    var dueAt: String?
    var project: String?
    var priority: String?
    var quiet: Bool?

    enum CodingKeys: String, CodingKey {
        case id, manager, title, notes, project, priority, quiet
        case createdAt = "created_at", updatedAt = "updated_at", doneAt = "done_at"
        case reopenedAt = "reopened_at", seenAt = "seen_at", cancelledAt = "cancelled_at", dueAt = "due_at"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        manager = try? c.decodeIfPresent(String.self, forKey: .manager)
        title = try? c.decodeIfPresent(String.self, forKey: .title)
        notes = try? c.decodeIfPresent(String.self, forKey: .notes)
        createdAt = try? c.decodeIfPresent(String.self, forKey: .createdAt)
        updatedAt = try? c.decodeIfPresent(String.self, forKey: .updatedAt)
        doneAt = try? c.decodeIfPresent(String.self, forKey: .doneAt)
        reopenedAt = try? c.decodeIfPresent(String.self, forKey: .reopenedAt)
        seenAt = try? c.decodeIfPresent(String.self, forKey: .seenAt)
        cancelledAt = try? c.decodeIfPresent(String.self, forKey: .cancelledAt)
        dueAt = try? c.decodeIfPresent(String.self, forKey: .dueAt)
        project = try? c.decodeIfPresent(String.self, forKey: .project)
        priority = try? c.decodeIfPresent(String.self, forKey: .priority)
        quiet = try? c.decodeIfPresent(Bool.self, forKey: .quiet)
    }
}

nonisolated struct CoreTaskWriteReplyWire: Decodable, Sendable {
    var task: CoreTaskWrittenWire
    var stillRunning: StillRunningWork?

    enum CodingKeys: String, CodingKey { case task, stillRunning = "still_running" }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        task = try c.decode(CoreTaskWrittenWire.self, forKey: .task)
        stillRunning = (try? c.decodeIfPresent(StillRunningWork.self, forKey: .stillRunning)) ?? nil
    }
}

/// One Personal To-dos module row, from `GET /items` or an item write reply.
nonisolated struct PersonalTodoItemWire: Decodable, Sendable {
    var id: String
    var title: String?
    var notes: String?
    var createdAt: String?
    var updatedAt: String?
    var doneAt: String?
    var dueAt: String?
    var dueDate: String?
    var remindAt: String?
    var remindedAt: String?
    var priority: String?
    var somedayUntil: String?
    var restoredAt: String?
    var scheduleOnly: Bool?
    var section: String?

    enum CodingKeys: String, CodingKey {
        case id, title, notes, priority, section
        case createdAt = "created_at", updatedAt = "updated_at", doneAt = "done_at"
        case dueAt = "due_at", dueDate = "due_date", remindAt = "remind_at", remindedAt = "reminded_at"
        case somedayUntil = "someday_until", restoredAt = "restored_at", scheduleOnly = "schedule_only"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        title = try? c.decodeIfPresent(String.self, forKey: .title)
        notes = try? c.decodeIfPresent(String.self, forKey: .notes)
        createdAt = try? c.decodeIfPresent(String.self, forKey: .createdAt)
        updatedAt = try? c.decodeIfPresent(String.self, forKey: .updatedAt)
        doneAt = try? c.decodeIfPresent(String.self, forKey: .doneAt)
        dueAt = try? c.decodeIfPresent(String.self, forKey: .dueAt)
        dueDate = try? c.decodeIfPresent(String.self, forKey: .dueDate)
        remindAt = try? c.decodeIfPresent(String.self, forKey: .remindAt)
        remindedAt = try? c.decodeIfPresent(String.self, forKey: .remindedAt)
        priority = try? c.decodeIfPresent(String.self, forKey: .priority)
        somedayUntil = try? c.decodeIfPresent(String.self, forKey: .somedayUntil)
        restoredAt = try? c.decodeIfPresent(String.self, forKey: .restoredAt)
        scheduleOnly = try? c.decodeIfPresent(Bool.self, forKey: .scheduleOnly)
        section = try? c.decodeIfPresent(String.self, forKey: .section)
    }
}

nonisolated struct PersonalTodoReplyWire: Decodable, Sendable {
    var item: PersonalTodoItemWire
}

nonisolated struct PersonalTodoListWire: Decodable, Sendable {
    var items: [PersonalTodoItemWire]?
    var due: TodoBoardDue?

    enum CodingKeys: String, CodingKey { case items, due }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        items = try? c.decodeIfPresent([PersonalTodoItemWire].self, forKey: .items)
        due = ((try? c.decodeIfPresent(TodoBoardDue.self, forKey: .due)) ?? nil).flatMap {
            $0.groups.contains { TodoBoardDueKey.all.contains($0.key) } ? $0 : nil
        }
    }
}

private nonisolated func todoDate(_ text: String?) -> Date? {
    text.flatMap(JSON.parseDate)
}

private nonisolated func todoPriority(_ raw: String?) -> String? {
    guard let raw, !raw.isEmpty, raw != "normal" else { return nil }
    return raw
}

extension CoreTaskSummaryWire {
    nonisolated func todo() -> TodoItem {
        var item = TodoItem(id: id, title: title ?? "", notes: nil, doneAt: todoDate(doneAt),
                            createdAt: todoDate(createdAt), updatedAt: todoDate(updatedAt),
                            cancelledAt: todoDate(cancelledAt), agents: [], quiet: quiet ?? false,
                            dueAt: todoDate(dueAt), priority: todoPriority(priority),
                            manager: manager.flatMap { $0.isEmpty ? nil : $0 }, project: project,
                            wait: wait, rolePipeline: rolePipeline,
                            effectiveDirectionID: effectiveDirectionID.flatMap { $0.isEmpty ? nil : $0 })
        item.itemType = .task
        return item
    }
}

extension CoreTaskWrittenWire {
    nonisolated func todo() -> TodoItem {
        let note = notes.flatMap { $0.isEmpty ? nil : $0 }
        var item = TodoItem(id: id, title: title ?? "", notes: note, doneAt: todoDate(doneAt),
                            createdAt: todoDate(createdAt), updatedAt: todoDate(updatedAt),
                            cancelledAt: todoDate(cancelledAt), agents: [], quiet: quiet ?? false,
                            dueAt: todoDate(dueAt), priority: todoPriority(priority),
                            reopenedAt: todoDate(reopenedAt),
                            manager: manager.flatMap { $0.isEmpty ? nil : $0 }, seenAt: todoDate(seenAt),
                            project: project)
        item.itemType = .task
        return item
    }
}

extension PersonalTodoItemWire {
    nonisolated func todo(manager stamp: String? = nil) -> TodoItem {
        let note = notes.flatMap { $0.isEmpty ? nil : $0 }
        var item = TodoItem(id: id, title: title ?? "", notes: note, doneAt: todoDate(doneAt),
                            createdAt: todoDate(createdAt), updatedAt: todoDate(updatedAt),
                            dueAt: todoDate(dueAt), dueDate: dueDate,
                            remindAt: todoDate(remindAt), remindedAt: todoDate(remindedAt), priority: todoPriority(priority),
                            manager: stamp, restoredAt: todoDate(restoredAt),
                            somedayUntil: todoDate(somedayUntil), scheduleOnly: scheduleOnly)
        item.itemType = .personal
        return item
    }
}

/// One read of the to-do list (`APIClient.todos(etag:)`): the rows (nil when the hub said the tagged list did not
/// change, a 304), each row's `view` by to-do id, the list's `counts` (#10226; neither from an older hub), and its tag.
nonisolated struct TodosPage: Equatable, Sendable {
    var list: [TodoItem]?
    var views: [String: TodoSummary] = [:]
    var counts: TodoCounts?
    /// The board's due buckets (`board.due`, #19376): the open to-dos overdue, due today and later, as the hub put them;
    /// nil from an older hub, or when the board or its `due` does not decode.
    var due: TodoBoardDue?
    var etag: String?
    /// The hub-wide to-do revision this answer is current at (`X-Persona-Todos-Revision`, #13804): nil from a hub
    /// without `todo_revision`, or when a write raced the read. A pushed read asks `GET /api/v1/todos/revision` with it.
    var revision: String?
    /// The manager's monotonic to-do write high-water mark in this answer; nil from an older hub.
    var writeSeq: UInt64? = nil
    /// On a Core list 304, the Personal To-dos side is still refreshed: these are its current rows, [] when the module
    /// is off or empty, nil when no personal read took place. `list` stays nil so the caller keeps the Core snapshot.
    var personalItems: [TodoItem]? = nil
}

/// What `GET /api/v1/todos/revision` said about the revision a client holds (#13804).
nonisolated enum TodoRevisionAnswer: Equatable, Sendable {
    /// Still the one held (304): the list did not change.
    case unchanged
    /// Another one (nil: the hub named none): the list is read again.
    case changed(String?)
}

/// Read-only goal review for a task with no formal criteria (`goal_review`, schema/wire/criterion-evidence.schema.json).
nonisolated struct TodoGoalReview: Codable, Hashable, Sendable {
    var text: String
    var checked: Bool?
    var met: Bool?
    var evidence: String?
    var artifacts: [TaskSupervision.Artifact]?

    init(text: String, checked: Bool? = nil, met: Bool? = nil, evidence: String? = nil,
         artifacts: [TaskSupervision.Artifact]? = nil) {
        self.text = text
        self.checked = checked
        self.met = met
        self.evidence = evidence
        self.artifacts = artifacts
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        text = (try? c.decodeIfPresent(String.self, forKey: .text)) ?? ""
        checked = try? c.decodeIfPresent(Bool.self, forKey: .checked)
        met = try? c.decodeIfPresent(Bool.self, forKey: .met)
        evidence = try? c.decodeIfPresent(String.self, forKey: .evidence)
        artifacts = (try? c.decodeIfPresent([TaskSupervision.Artifact].self, forKey: .artifacts)) ?? nil
    }
}

/// A todo (docs/assistant/todos.md); a task is one whose `origin` is an assistant conversation.
nonisolated struct TodoItem: Codable, Hashable, Identifiable, Sendable {
    nonisolated struct Space: Codable, Hashable, Sendable {
        var machineID: String
        var space: String
        var linkedAt: Date?

        enum CodingKeys: String, CodingKey {
            case space
            case machineID = "machine_id", linkedAt = "linked_at"
        }
    }

    nonisolated struct Agent: Codable, Hashable, Sendable {
        var machineID: String
        var sessionID: String
        var title: String?
        var cwd: String?
        var agent: String?
        var startError: String?
        var releasedAt: Date?
        var linkedAt: Date?
        var source: String?
        var via: String?
        var dismissedAt: Date? = nil

        enum CodingKeys: String, CodingKey {
            case title, cwd, agent, source, via
            case machineID = "machine_id", sessionID = "session_id", startError = "start_error",
                 releasedAt = "released_at", linkedAt = "linked_at", dismissedAt = "dismissed_at"
        }

        var isActive: Bool { releasedAt == nil }
        var isDismissed: Bool { dismissedAt != nil }
    }

    var id: String
    var title: String
    var notes: String?
    var doneAt: Date?
    var createdAt: Date?
    var updatedAt: Date?
    /// When it was last reopened (by the user, or by the hub when its agent got more work); nil from older hubs.
    var reopenedAt: Date?
    /// When the owner last looked at it in Just finished: Got It, or opening it (#5707, `seen_at`); one seen since it got
    /// there is filed under Done (`TodoTriageLogic`). Nil when never seen, and from older hubs.
    var seenAt: Date?
    var origin: String?
    /// `concern` for something the owner raised in the main conversation; nil for an ordinary to-do or an older hub.
    /// Kept as a string so a kind this build does not know remains an ordinary to-do (#3582).
    var kind: String?
    /// The effective item type sent on list reads by hubs with To-dos v2 enabled.
    var itemType: TodoBoardItemType?
    private var audience: String?
    /// Older list responses use the presence of a brief to identify work. Keep just that marker in the cache.
    private nonisolated struct BriefMarker: Codable, Hashable, Sendable {}
    private var brief: BriefMarker?
    var planID: String?
    /// The task's agent did not start, and why: the hub ended the todo there (it is done, #1077).
    var startError: String?
    /// "auto" when the hub marked the task done because its work was judged finished, with why (#1092,
    /// docs/assistant/todos.md「Automatic completion」); nil when the user did.
    var doneBy: String?
    var doneReason: String?
    /// Closed by cancellation, with why; both are additive so older hubs and caches still decode (#5732).
    var cancelledAt: Date?
    var cancelledReason: String?
    var agents: [Agent]
    var spaces: [Space]?
    /// How far its work got (`stage`): one of `TodoStage`'s values, empty when the hub does not know (#2776). Kept as
    /// the hub sent it: a value this build does not know draws no stage bar either.
    var stage: String?
    /// The pull request its work is in (`pr_url`, #2768); nil from a hub without it.
    var prURL: String?
    /// Fresh hub-read facts for the current PR and earlier PRs of the same task (#7935).
    var prStatus: TodoPRStatus?
    var otherPRs: [TodoPRStatus]?
    /// `code` or `general` (`stage_kind`, #3380): general work draws no stage bar, since its status already says how it
    /// goes. Nil from a hub without it, which keeps the bar for any stage.
    var stageKind: String?
    /// Closed with nothing left to deploy (`stage_done`, #11590): the bar ends with Done after `stage`. False while open,
    /// for work that went out or waits to, and from a hub without it.
    var stageDone: Bool
    /// Started from the main conversation while Notify Main-Chat Tasks Only in the Main Chat was on (#1731, fixed when the hub made it):
    /// the main conversation tells the user about it, nothing else does (the island, notifications, badges, the watch).
    /// Its card in the conversation shows as always. False from a hub without it.
    var quiet: Bool
    /// The main conversation supervises it (#3124, `Supervision.swift`): what done means, its reviews, its agent's
    /// latest report. Nil for a todo that is not supervised, from an older hub, or when it does not decode.
    var supervision: TaskSupervision?
    /// The current owner decision or verification round; malformed asks never hide the task.
    var ask: TodoAsk?
    /// When it is due (#1683, docs/assistant/todos.md "Due date, reminder, priority"): a moment, or a day ("yyyy-MM-dd",
    /// due by its end in the user's time zone); at most one. Nil from a hub without them.
    var dueAt: Date?
    var dueDate: String?
    /// When the phone is pushed about it, and when that was done (a new time is pushed again).
    var remindAt: Date?
    var remindedAt: Date?
    /// "high" or "low"; nil is normal.
    var priority: String?
    /// Where its finished work stands (`delivery`, docs/assistant/todos.md "Delivery"); nil from a hub without it.
    var delivery: TodoDelivery?
    /// The to-dos that carried the same brief, oldest first (#5732); nil on older hubs and caches.
    var lineage: [TodoLineageStep]?
    /// Nobody is working on it (#3618, docs/assistant/todos.md "Nobody is working on this"): every agent of this open
    /// to-do is gone and nothing brings one back. Nil otherwise, and from a hub before it.
    var orphaned: TodoOrphaned?
    /// The manager whose to-do it is, as the hub's merged list stamps it (docs/protocol/protocol.md "Per-manager
    /// routing"): the pages list the current assistant's, and a request about it names this one. Nil with one manager,
    /// and on an answer about one to-do, which keeps the stamp the list gave it.
    var manager: String?
    /// The round of a decision that waits on the owner (`decision_review`): what Later / Don't handle on its row refer to.
    var decisionReview: DecisionReview?
    /// The knowledge-base project it belongs to (#2581, docs/assistant/todos.md "Project"): its slug; nil for none.
    var project: String?
    /// The hub's completion check of its last stretch of work (#3180, docs/assistant/todos.md "Automatic completion"):
    /// why a stopped task is still open (`stoppedReason`). Nil before the first check, and from older hubs.
    var check: TodoCheck?
    /// The to-do whose request this one is a step of (`part_of`), and the steps of that request it waits for (`after`):
    /// docs/assistant/todos.md "Requests in pieces". Nil for a to-do that is no step, and from older hubs.
    var partOf: String?
    var after: [String]?
    /// The hub's read of `after` (#25039): each to-do it waits for with its title and whether it is done. Nil when it
    /// waits for none, and from older hubs (`after` alone then).
    var prerequisites: [TodoPrerequisite]?
    /// When the owner last brought it back from Inactive (`restored_at`), and when a to-do put off to Someday comes back
    /// (`someday_until`, the year 9999 for no date): docs/assistant/todos.md "Restores and Someday" (#10226). Nil when
    /// never restored, while not put off, and from older hubs. Its `view` says where they file it; these are the facts.
    var restoredAt: Date?
    var somedayUntil: Date?
    /// Personal To-dos module rows that project schedule-only Core tasks are filtered out of the merged list (#34278).
    var scheduleOnly: Bool?
    /// Strongly-typed waiting reason computed by the server (`wait`, #16168): non-nil while the task is projected into
    /// Waiting, nil otherwise and on older hubs. Clients render it directly without deriving waiting state themselves.
    var wait: TodoWait?
    /// Read-only goal review for tasks without formal `done_when` criteria (`goal_review`); nil on older hubs.
    var goalReview: TodoGoalReview?
    /// Compact summary of the task's role-orchestration pipeline (`role_pipeline`); nil when absent or on older hubs.
    var rolePipeline: RolePipelineSummary?
    /// Owning direction conversation (`direction_id`) and effective direction (`effective_direction_id`); nil when unset.
    var directionID: String?
    var effectiveDirectionID: String?

    enum CodingKeys: String, CodingKey {
        case id, title, notes, origin, kind, agents, spaces, quiet, stage, supervision, priority, ask, delivery, lineage, manager, orphaned, project, check, after, wait
        case prerequisites
        case audience, brief
        case decisionReview = "decision_review", itemType = "item_type", goalReview = "goal_review"
        case rolePipeline = "role_pipeline", directionID = "direction_id", effectiveDirectionID = "effective_direction_id"
        case doneAt = "done_at", createdAt = "created_at", updatedAt = "updated_at", reopenedAt = "reopened_at", seenAt = "seen_at", planID = "plan_id", startError = "start_error",
             doneBy = "done_by", doneReason = "done_reason", cancelledAt = "cancelled_at", cancelledReason = "cancelled_reason", prURL = "pr_url", dueAt = "due_at", dueDate = "due_date",
             prStatus = "pr_status", otherPRs = "other_prs", remindAt = "remind_at", remindedAt = "reminded_at", partOf = "part_of", restoredAt = "restored_at",
             somedayUntil = "someday_until", scheduleOnly = "schedule_only", stageKind = "stage_kind", stageDone = "stage_done"
    }

    init(id: String, title: String, notes: String? = nil, doneAt: Date? = nil, createdAt: Date? = nil, updatedAt: Date? = nil,
         origin: String? = nil, planID: String? = nil, startError: String? = nil, doneBy: String? = nil, doneReason: String? = nil,
         cancelledAt: Date? = nil, cancelledReason: String? = nil,
         agents: [Agent] = [], spaces: [Space]? = nil, quiet: Bool = false, stage: String? = nil, prURL: String? = nil,
         prStatus: TodoPRStatus? = nil, otherPRs: [TodoPRStatus]? = nil,
         supervision: TaskSupervision? = nil, dueAt: Date? = nil, dueDate: String? = nil, remindAt: Date? = nil,
         remindedAt: Date? = nil, priority: String? = nil, ask: TodoAsk? = nil, reopenedAt: Date? = nil,
         delivery: TodoDelivery? = nil, lineage: [TodoLineageStep]? = nil, manager: String? = nil, seenAt: Date? = nil,
         decisionReview: DecisionReview? = nil, orphaned: TodoOrphaned? = nil, project: String? = nil, kind: String? = nil, check: TodoCheck? = nil,
         partOf: String? = nil, after: [String]? = nil, restoredAt: Date? = nil, somedayUntil: Date? = nil, scheduleOnly: Bool? = nil,
         stageKind: String? = nil, stageDone: Bool = false, wait: TodoWait? = nil, goalReview: TodoGoalReview? = nil,
         rolePipeline: RolePipelineSummary? = nil, directionID: String? = nil, effectiveDirectionID: String? = nil) {
        self.id = id
        self.title = title
        self.notes = notes
        self.doneAt = doneAt
        self.createdAt = createdAt
        self.updatedAt = updatedAt
        self.origin = origin
        self.planID = planID
        self.startError = startError
        self.doneBy = doneBy
        self.doneReason = doneReason
        self.cancelledAt = cancelledAt
        self.cancelledReason = cancelledReason
        self.agents = agents
        self.spaces = spaces
        self.quiet = quiet
        self.stage = stage
        self.prURL = prURL
        self.prStatus = prStatus
        self.otherPRs = otherPRs
        self.supervision = supervision
        self.dueAt = dueAt
        self.dueDate = dueDate
        self.remindAt = remindAt
        self.remindedAt = remindedAt
        self.priority = priority
        self.ask = ask
        self.reopenedAt = reopenedAt
        self.delivery = delivery
        self.lineage = lineage
        self.manager = manager
        self.seenAt = seenAt
        self.decisionReview = decisionReview
        self.orphaned = orphaned
        self.project = project
        self.kind = kind
        self.check = check
        self.partOf = partOf
        self.after = after
        self.restoredAt = restoredAt
        self.somedayUntil = somedayUntil
        self.scheduleOnly = scheduleOnly
        self.stageKind = stageKind
        self.stageDone = stageDone
        self.wait = wait
        self.goalReview = goalReview
        self.rolePipeline = rolePipeline
        self.directionID = directionID
        self.effectiveDirectionID = effectiveDirectionID
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
        notes = try c.decodeIfPresent(String.self, forKey: .notes)
        doneAt = try c.decodeIfPresent(Date.self, forKey: .doneAt)
        createdAt = try c.decodeIfPresent(Date.self, forKey: .createdAt)
        updatedAt = try c.decodeIfPresent(Date.self, forKey: .updatedAt)
        origin = try c.decodeIfPresent(String.self, forKey: .origin)
        itemType = try c.decodeIfPresent(TodoBoardItemType.self, forKey: .itemType)
        audience = try c.decodeIfPresent(String.self, forKey: .audience)
        brief = try c.decodeIfPresent(BriefMarker.self, forKey: .brief)
        planID = try c.decodeIfPresent(String.self, forKey: .planID)
        startError = try c.decodeIfPresent(String.self, forKey: .startError)
        doneBy = try c.decodeIfPresent(String.self, forKey: .doneBy)
        doneReason = try c.decodeIfPresent(String.self, forKey: .doneReason)
        cancelledAt = (try? c.decodeIfPresent(Date.self, forKey: .cancelledAt)) ?? nil
        cancelledReason = try c.decodeIfPresent(String.self, forKey: .cancelledReason)
        agents = try c.decodeIfPresent([Agent].self, forKey: .agents) ?? []
        spaces = try c.decodeIfPresent([Space].self, forKey: .spaces)
        quiet = try c.decodeIfPresent(Bool.self, forKey: .quiet) ?? false
        // A hub before #2776 / #2768 sends neither: old payloads decode as before.
        stage = try c.decodeIfPresent(String.self, forKey: .stage)
        prURL = try c.decodeIfPresent(String.self, forKey: .prURL)
        prStatus = (try? c.decodeIfPresent(TodoPRStatus.self, forKey: .prStatus)) ?? nil
        otherPRs = (try? c.decodeIfPresent([TodoPRStatus].self, forKey: .otherPRs)) ?? nil
        // Optional and new (#3124): one that does not decode is as if there were none, never the whole todo failing.
        supervision = (try? c.decodeIfPresent(TaskSupervision.self, forKey: .supervision)) ?? nil
        // New (#1683): absent from older hubs; one that does not decode is as if there were none.
        dueAt = (try? c.decodeIfPresent(Date.self, forKey: .dueAt)) ?? nil
        dueDate = (try? c.decodeIfPresent(String.self, forKey: .dueDate)) ?? nil
        remindAt = (try? c.decodeIfPresent(Date.self, forKey: .remindAt)) ?? nil
        remindedAt = (try? c.decodeIfPresent(Date.self, forKey: .remindedAt)) ?? nil
        priority = (try? c.decodeIfPresent(String.self, forKey: .priority)) ?? nil
        ask = (try? c.decodeIfPresent(TodoAsk.self, forKey: .ask)) ?? nil
        // New (#3206): absent from older hubs; one that does not decode is as if there were none.
        reopenedAt = (try? c.decodeIfPresent(Date.self, forKey: .reopenedAt)) ?? nil
        // New (#5707): absent from older hubs; one that does not decode is as if it was never seen.
        seenAt = (try? c.decodeIfPresent(Date.self, forKey: .seenAt)) ?? nil
        delivery = (try? c.decodeIfPresent(TodoDelivery.self, forKey: .delivery)) ?? nil
        lineage = (try? c.decodeIfPresent([TodoLineageStep].self, forKey: .lineage)) ?? nil
        manager = try c.decodeIfPresent(String.self, forKey: .manager)
        // New: only on an open task whose latest review needs the owner; one that does not decode is as if there were none.
        decisionReview = (try? c.decodeIfPresent(DecisionReview.self, forKey: .decisionReview)) ?? nil
        // New (#3618): absent from older hubs; one that does not decode is as if there were none.
        orphaned = (try? c.decodeIfPresent(TodoOrphaned.self, forKey: .orphaned)) ?? nil
        // New (#2581): absent with none and from older hubs; "" is none too.
        project = ((try? c.decodeIfPresent(String.self, forKey: .project)) ?? nil).flatMap { $0.isEmpty ? nil : $0 }
        // New (#3582): absent on older hubs and caches; an unknown value is an ordinary to-do, never a decode failure.
        kind = (try? c.decodeIfPresent(String.self, forKey: .kind)) ?? nil
        // New (#3180): absent before the first check and from older hubs; one that does not decode is as if there were none.
        check = (try? c.decodeIfPresent(TodoCheck.self, forKey: .check)) ?? nil
        // New (#10226): absent for a to-do that is no step, never restored or not put off, and from older hubs; one that
        // does not decode is as if there were none.
        partOf = ((try? c.decodeIfPresent(String.self, forKey: .partOf)) ?? nil).flatMap { $0.isEmpty ? nil : $0 }
        after = (try? c.decodeIfPresent([String].self, forKey: .after)) ?? nil
        prerequisites = (try? c.decodeIfPresent([TodoPrerequisite].self, forKey: .prerequisites)) ?? nil
        restoredAt = (try? c.decodeIfPresent(Date.self, forKey: .restoredAt)) ?? nil
        somedayUntil = (try? c.decodeIfPresent(Date.self, forKey: .somedayUntil)) ?? nil
        scheduleOnly = try? c.decodeIfPresent(Bool.self, forKey: .scheduleOnly)
        // New (#3380, #11590): absent from older hubs; one that does not decode is as if there were none.
        stageKind = (try? c.decodeIfPresent(String.self, forKey: .stageKind)) ?? nil
        stageDone = (try? c.decodeIfPresent(Bool.self, forKey: .stageDone)) ?? false
        // New (#16168): server-computed waiting reason; absent on non-waiting rows and older hubs.
        wait = (try? c.decodeIfPresent(TodoWait.self, forKey: .wait)) ?? nil
        goalReview = (try? c.decodeIfPresent(TodoGoalReview.self, forKey: .goalReview)) ?? nil
        // Role-orchestration pipeline summary and direction scope; lenient so older hubs and malformed payloads decode safely.
        rolePipeline = (try? c.decodeIfPresent(RolePipelineSummary.self, forKey: .rolePipeline)) ?? nil
        directionID = ((try? c.decodeIfPresent(String.self, forKey: .directionID)) ?? nil).flatMap { $0.isEmpty ? nil : $0 }
        effectiveDirectionID = ((try? c.decodeIfPresent(String.self, forKey: .effectiveDirectionID)) ?? nil).flatMap { $0.isEmpty ? nil : $0 }
    }

    /// An ended task cannot keep an old decision card alive.
    var openAsk: TodoAsk? { doneAt == nil && ask?.askedAt.isEmpty == false ? ask : nil }
    /// "Nobody is working on this" and why, for an open to-do the hub found orphaned (the web's `orphanedLine`); nil
    /// for every other.
    var orphanedLine: String? { doneAt == nil ? orphaned?.line : nil }
    var activeAgents: [Agent] { agents.filter(\.isActive) }
    /// Write replies can omit the effective type and the brief included with a list row.
    mutating func keepListClassification(from previous: TodoItem) {
        itemType = itemType ?? previous.itemType
        brief = brief ?? previous.brief
    }

    /// Mirrors Web's `isAgentTask`: use the hub's type first, then its audience and legacy task fields.
    var isAgentTask: Bool {
        switch itemType {
        case .personal, .quick, .concern: return false
        case .task, .goal: return true
        case .unknown, nil: break
        }
        switch audience {
        case "autonomous": return true
        case "human": return false
        default:
            return !agents.isEmpty || supervision != nil || brief != nil
                || origin?.isEmpty == false || planID?.isEmpty == false || failedToStart
        }
    }
    /// The domain a row belongs to in the strict Tasks/Personal split (#34278): Agent tasks use Core `/tasks`, plain
    /// personal to-dos use the Personal To-dos module.
    var domain: TodoDomain { isAgentTask ? .task : .personal }

    /// The hub ended it because its agent did not start.
    var failedToStart: Bool { !(startError ?? "").isEmpty }
    /// Only the exact kind is a concern; missing and future kinds stay ordinary to-dos.
    var isConcern: Bool { kind == "concern" }
    /// The hub marked it done because its task's work was judged finished; reopening undoes it.
    var autoDone: Bool { doneAt != nil && doneBy == "auto" }
    /// Cancellation is not completion, including the legacy supervision-only form (#5732).
    var isCancelled: Bool { cancelledAt != nil || doneBy == "cancelled" || doneBy == "review" && reviewState == .cancelled }
    var cancellationReason: String? { isCancelled ? cancelledReason ?? doneReason : nil }

    /// Why a stopped task is still open (#3180; the web's `stoppedReason`): the judge's reason ("" when it gave none)
    /// while the task is neither working nor done and its check, newer than its latest reopen, found it not done; nil
    /// with no check, or one that says done or unsure. `working`: whether the task's row says it works.
    func stoppedReason(working: Bool) -> String? {
        guard let check, !check.verdict.isEmpty, doneAt == nil, !working else { return nil }
        if check.verdict == "done" || check.verdict == "unsure" { return nil }
        if let reopenedAt, !((check.at ?? .distantPast) >= reopenedAt) { return nil }
        return (check.reason ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
    }
}

/// Plain-language display names for role-pipeline stages, shared across plan cards, launch receipts, trays, and dock.
nonisolated extension RolePipelineStageKind {
    var displayName: String {
        switch self {
        case .investigate: String(localized: "Investigate")
        case .design: String(localized: "Design")
        case .implement: String(localized: "Implement")
        case .verify: String(localized: "Verify")
        case .review: String(localized: "Review")
        case .custom: String(localized: "Custom")
        case .unknown(let raw):
            raw.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? String(localized: "Stage") : raw
        }
    }
}

/// A completion check (`check`, #3180): `verdict` is `done`, `not_done`, `waiting`, `needs_user`, `undelivered` or
/// `unsure` (others may come), `reason` the judge's line in the user's language, `at` when it judged.
nonisolated struct TodoCheck: Codable, Hashable, Sendable {
    var verdict: String
    var reason: String?
    var at: Date?

    enum CodingKeys: String, CodingKey { case verdict, reason, at }

    init(verdict: String, reason: String? = nil, at: Date? = nil) {
        self.verdict = verdict
        self.reason = reason
        self.at = at
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        verdict = (try? c.decodeIfPresent(String.self, forKey: .verdict)) ?? ""
        reason = (try? c.decodeIfPresent(String.self, forKey: .reason)) ?? nil
        at = (try? c.decodeIfPresent(Date.self, forKey: .at)) ?? nil
    }
}

/// Why nobody works on an open to-do (`orphaned`, #3618): `error` (its agent closed after a model error nothing
/// retries), `offline` (its computer is not connected) or `closed` (the tabs of its agents are closed and nothing
/// wakes them); `since` is when the hub first saw it so. Kept as the hub sent it: a reason this build does not know
/// says only that nobody is working on it.
nonisolated struct TodoOrphaned: Codable, Hashable, Sendable {
    var reason: String?
    var since: Date?

    enum CodingKeys: String, CodingKey { case reason, since }

    init(reason: String? = nil, since: Date? = nil) {
        self.reason = reason
        self.since = since
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        reason = try? c.decodeIfPresent(String.self, forKey: .reason)
        since = try? c.decodeIfPresent(Date.self, forKey: .since)
    }

    /// The reason in a few words; nil for one this build does not know.
    var reasonText: String? {
        switch reason {
        case "error": String(localized: "closed after an error")
        case "offline": String(localized: "computer offline")
        case "closed": String(localized: "closed [Orphaned]")
        default: nil
        }
    }

    /// "Nobody is working on this · closed after an error".
    var line: String {
        let lead = String(localized: "Nobody is working on this")
        guard let reasonText else { return lead }
        return String(localized: "\(lead) · \(reasonText)")
    }
}

/// Where a task's finished work stands (`delivery`): `live`, `pr`, `merged`, `off` or `none`, what holds it and who
/// can unhold it. Kept as the hub sent it; a state this build does not know is just not one of those.
nonisolated struct TodoDelivery: Codable, Hashable, Sendable {
    var state: String
    var gate: String?
    var unblock: String?
    var at: Date?

    var waitsForOwner: Bool {
        unblock == "user" && (state == "pr" || state == "merged" || state == "off")
    }

    /// An owner hold its Agent reported on a supervised task that the supervisor has not read yet (`unblock`
    /// `supervisor`, #13191): the supervisor's to turn into a decision, park or send on, never the owner's Needs You.
    var heldForSupervisor: Bool {
        unblock == "supervisor" && (state == "pr" || state == "merged" || state == "off")
    }

    enum CodingKeys: String, CodingKey { case state, gate, unblock, at }

    init(state: String, gate: String? = nil, unblock: String? = nil, at: Date? = nil) {
        self.state = state
        self.gate = gate
        self.unblock = unblock
        self.at = at
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        state = (try? c.decodeIfPresent(String.self, forKey: .state)) ?? ""
        gate = (try? c.decodeIfPresent(String.self, forKey: .gate)) ?? nil
        unblock = (try? c.decodeIfPresent(String.self, forKey: .unblock)) ?? nil
        at = (try? c.decodeIfPresent(Date.self, forKey: .at)) ?? nil
    }
}

/// The agents of quiet tasks (#1731, `TodoItem.quiet`): the main conversation tells the user about them, so the island,
/// notifications, badges, the watch and the Mac's menu bar leave them out. The hub marks such a session `quiet` itself;
/// the todo list is the fallback for a session the hub has not sent again since (and for a cache from before).
nonisolated struct QuietTasks: Equatable, Sendable {
    /// The quiet todos' ids.
    var todos: Set<String> = []
    /// "machine/session" of every agent a quiet todo has had: a released one too, its finish stays the conversation's.
    var agents: Set<String> = []

    init(todos: Set<String> = [], agents: Set<String> = []) {
        self.todos = todos
        self.agents = agents
    }

    init(_ list: some Sequence<TodoItem>) {
        for t in list where t.quiet {
            todos.insert(t.id)
            for a in t.agents { agents.insert(Self.key(machine: a.machineID, session: a.sessionID)) }
        }
    }

    static func key(machine: String, session: String) -> String { machine + "/" + session }

    /// A session of the todos' hub (the caller checks the group): quiet by the hub's word, its todo, or a quiet todo
    /// that has it as an agent.
    func covers(_ s: Session) -> Bool {
        if s.quiet { return true }
        if let id = s.todo?.id, todos.contains(id) { return true }
        return agents.contains(Self.key(machine: s.machineID, session: s.sessionID))
    }

    /// A fleet item's id ("machine/session") or a session key of the todos' hub without a session at hand.
    func covers(machine: String, session: String) -> Bool { agents.contains(Self.key(machine: machine, session: session)) }
}

extension QuietTasks {
    /// The watch's lists (#1731): the sessions without the quiet ones, and the questions without theirs.
    static func leavingOut(sessions: [Session], interactions: [Interaction], quiet: (Session) -> Bool)
        -> (sessions: [Session], interactions: [Interaction]) {
        let keys = Set(sessions.filter(quiet).map(\.key))
        guard !keys.isEmpty else { return (sessions, interactions) }
        return (sessions.filter { !keys.contains($0.key) }, interactions.filter { !keys.contains($0.sessionKey) })
    }
}

/// Shaping of the cards the watch pulls itself from GET /api/v1/interactions.
nonisolated enum WatchInteractions {
    /// A muted agent's or space's card stays off the watch entirely (#4360): no row and no buzz when it arrives,
    /// like the phone's Agents badge and inbox. The hub stamps `muted`; an older hub leaves it false. A question the
    /// assistant is still looking at stays off too (#544): it buzzes once it is handed to the user. So does a card its
    /// task's supervisor holds (`Interaction.supervisorHeld`): the watch would answer it with a tap.
    /// A display copy also stays out: its authoritative card is the watch's one row and one buzz.
    static func leavingMuted(_ interactions: [Interaction]) -> [Interaction] {
        interactions.filter { !$0.isDisplayMirror && !$0.muted && !$0.isDelegating && $0.answerableHere }
    }

    /// Cards passed to `WatchPet.status`: keeps non-muted pending cards (including delegating questions, which stay
    /// answerable under D11 even though `leavingMuted` hides them from the wrist list until handed over) alongside
    /// supervisor-held cards so `WatchPet.status` only treats a `needs_you` session as held-only when every pending
    /// card on it is held by its supervisor.
    static func forPet(_ interactions: [Interaction]) -> [Interaction] {
        interactions.filter { $0.supervisorHeld || !$0.muted }
    }

    /// The cards the watch has not shown yet: only these are worth a buzz. Called after the muted ones are out, so a
    /// muted card arriving never plays the notification sound.
    static func newOnes(in interactions: [Interaction], alreadyShown: [Interaction]) -> [Interaction] {
        interactions.filter { ix in !alreadyShown.contains { $0.uid == ix.uid } }
    }
}

/// A small, value-only snapshot of the work a tray row shows. It does not carry transcripts or subscribe to every session.
nonisolated struct AssistantTrayActivity: Hashable, Sendable {
    struct Workflow: Hashable, Sendable {
        var title: String
        var phase: String?
        var counts: String?
        var startedAt: Date? = nil
    }

    var backgroundTasks = 0
    var subagents = 0
    var workflows: [Workflow] = []
    var workflowCount = 0
    /// An older complete response may say background work runs without listing its kind.
    var reportedBackgroundWork = false

    var isActive: Bool { backgroundTasks > 0 || subagents > 0 || workflowCount > 0 || reportedBackgroundWork }

    init() {}

    init(sessions: [Session]) {
        var seen = Set<SessionKey>()
        for session in sessions where seen.insert(session.key).inserted {
            let background = session.background ?? []
            // Fresh bounded-summary counts, including omitted zeros, win over retained chat arrays (#3588).
            if session.listWaiting != nil || session.listBackgroundTasksCount != nil {
                let count = max(0, session.listRunningWorkflows ?? 0)
                let agents = max(0, session.listRunningSubagents ?? 0)
                workflowCount += count
                subagents += agents
                backgroundTasks += max(0, session.listBackgroundTasksCount ?? ((session.listBackgroundCount ?? 0) - count - agents))
                if count > 0, let run = session.listWorkflowProgress, run.isRunning {
                    workflows.append(Workflow(title: run.title, phase: run.phaseLabel, counts: run.counts, startedAt: run.startedAt))
                }
                continue
            }
            reportedBackgroundWork = reportedBackgroundWork || (session.backgroundWorking && !session.backgroundWaiting)
            let runs = session.runningWorkflows
            let workflowMarkers = background.filter { task in
                task.isWorkflow && !(session.workflows ?? []).contains { run in
                    (run.id == task.runID || run.taskID == task.id) && !run.isRunning
                }
            }
            let count = max(runs.count, session.listRunningWorkflows ?? 0, workflowMarkers.count)
            workflowCount += count
            workflows += runs.map { Workflow(title: $0.title, phase: $0.phaseLabel, counts: $0.counts, startedAt: $0.startedAt) }
            let listedAgents = session.subagents ?? []
            let backgroundAgents = background.filter { task in
                task.isAgent && !listedAgents.contains { $0.id == task.id && !$0.running }
            }
            let agentIDs = Set(listedAgents.filter(\.running).map(\.id) + backgroundAgents.map(\.id))
            subagents += max(agentIDs.count, session.listRunningSubagents ?? 0)
            if session.background != nil {
                backgroundTasks += background.filter { !$0.isWorkflow && !$0.isAgent }.count
            } else {
                // Bounded lists include compatibility workflow markers in background_count too.
                backgroundTasks += max(0, (session.listBackgroundCount ?? 0) - count)
            }
        }
        workflows = workflows.enumerated().sorted { a, b in
            let first = a.element.startedAt ?? .distantPast, second = b.element.startedAt ?? .distantPast
            return first != second ? first > second : a.offset < b.offset
        }.map(\.element)
    }
}

/// An agent going on (Needs You / Working) as the main conversation's dock shows it after the tasks (#1113): the ones the user
/// opened on the Agents page, which no conversation's task stands for. Made from the Agents page's session list, so
/// it follows the agents without a poll of its own.
nonisolated struct DockAgent: Hashable, Identifiable, Sendable {
    var key: SessionKey
    var title: String
    var state: AgentState
    /// When it entered its state (the hub's `state_since`): the newest first among the same state.
    var since: Date?
    /// The todo it works for, as the hub tags the session (a task's, or one made by hand).
    var todoID: String?
    var activity: AssistantTrayActivity
    var backgroundWaiting: Bool

    var id: SessionKey { key }
    var isWaiting: Bool { state == .needsYou }

    init(key: SessionKey, title: String, state: AgentState, since: Date? = nil, todoID: String? = nil,
         activity: AssistantTrayActivity = .init(), backgroundWaiting: Bool = false) {
        self.key = key
        self.title = title
        self.state = state
        self.since = since
        self.todoID = todoID
        self.activity = activity
        self.backgroundWaiting = backgroundWaiting
    }

    /// The agents going on in a session list (Persona's own conversations are not agents): waiting for the user
    /// first, then the newest. Only what a pill shows goes in, so it changes when a pill would. A child the hub
    /// folded under a listed parent is not a pill of its own (`ChildSessions`). A subtask the hub did not fold (a
    /// Codex subagent, an agent another agent created) is left out while a session above it is going too, which
    /// stands for it (`CodexTasks`); one that waits for the user never is.
    @MainActor static func going(_ sessions: [Session]) -> [DockAgent] {
        let sessions = ChildSessions.fold(sessions)
        let goes = { (s: Session) in !s.assistant && (s.state == .needsYou || s.state == .working) }
        var going = sessions.filter(goes)
        if going.contains(where: \.isNestedSubtask), let parent = CodexTasks.parents(sessions, runs: goes) {
            going = sessions.indices.filter { parent[$0] < 0 && goes(sessions[$0]) }.map { sessions[$0] }
        }
        return going
            .map { DockAgent(key: $0.key, title: $0.displayTitle, state: $0.state, since: $0.stateSince, todoID: $0.todo?.id,
                             activity: AssistantTrayActivity(sessions: [$0]), backgroundWaiting: $0.waitsToBeWoken) }
            .sorted { a, b in
                if a.state.priority != b.state.priority { return a.state.priority < b.state.priority }
                if a.since != b.since { return (a.since ?? .distantPast) > (b.since ?? .distantPast) }
                return a.key.path < b.key.path
            }
    }

    /// What a conversation's dock shows after its tasks: in the main conversation, every agent going on that no task
    /// stands for (a task's agents are its pill already, whichever conversation opened it); elsewhere nothing.
    /// `taskAgents` are the agents of the tasks not done. An agent the hub tags with a todo shows only when that todo
    /// is one of `manualTodos` (made by hand): a task the todo list has not caught up with yet stays out too. Those
    /// are the todos of `group`'s hub; another group's agent tagged with a todo of its own hub stays out.
    static func shown(_ going: [DockAgent], conversation: String, main: String?, group: String,
                      taskAgents: Set<SessionKey>, manualTodos: Set<String>) -> [DockAgent] {
        guard let main, !main.isEmpty, conversation == main else { return [] }
        return going.filter { a in
            guard !taskAgents.contains(a.key) else { return false }
            guard let todo = a.todoID else { return true }
            return a.key.group == group && manualTodos.contains(todo)
        }
    }
}

/// Where a task is, from its todo and its agents' states (docs/assistant/todos.md「State calculation rules」, the hub's taskState).
nonisolated enum TaskState: String, Sendable, CaseIterable {
    /// `waiting`: its agents ended their turn, yet something brings one back, its background work or the hub's wake-up
    /// (`Session.waitsToBeWoken`, #3274); only a task nothing brings back is `followup`.
    case needsYou, working, unread, waiting, followup, notStarted, done, failed

    /// `agents`: the states of the agents that do not wait to be woken; `waiting`: whether one does.
    init(todo: TodoItem, agents: [AgentState], waiting: Bool = false) {
        if todo.failedToStart { self = .failed; return }
        if todo.doneAt != nil { self = .done; return }
        if todo.openAsk != nil { self = .needsYou; return }
        let has = Set(agents)
        if has.contains(.needsYou) { self = .needsYou }
        else if has.contains(.unread) { self = .unread }
        else if has.contains(.working) { self = .working }
        else if waiting { self = .waiting }
        else if !agents.isEmpty { self = .followup }
        else { self = .notStarted }
    }

    /// From the task's agents as the app has them: one that waits to be woken makes it waiting, not stopped (#3274).
    init(todo: TodoItem, sessions: [Session]) {
        let waits = sessions.filter(\.waitsToBeWoken)
        let others = sessions.filter { !$0.waitsToBeWoken }.map(\.state)
        self.init(todo: todo, agents: others, waiting: !waits.isEmpty)
    }

    /// The agent state whose tone and mark the task borrows.
    var agentState: AgentState {
        switch self {
        case .needsYou: .needsYou
        case .working, .waiting, .notStarted: .working
        case .unread, .done: .unread
        case .followup, .failed: .idle
        }
    }

    /// Lower sorts first in the dock and the board: what waits for the user, then what runs, then the rest.
    var priority: Int {
        switch self {
        case .needsYou: 0
        case .working, .waiting, .notStarted: 1
        case .unread: 2
        case .followup: 3
        case .done, .failed: 4
        }
    }

    /// The task finished its work (its last turn ended and nothing waits), or never began it.
    var isSettled: Bool { self == .unread || self == .followup || self == .done || self == .failed }

    /// Nothing of the task runs (it ended, stopped, or its agent never started; `notStarted` stays when the hub never
    /// said how the start went): the user may take it out of the conversation.
    var isRemovable: Bool { self != .working && self != .waiting && self != .needsYou }
}

/// What a task's card says its agent is on now (docs/assistant/unified-entry.md「Task cards」): its latest words, or — while it
/// only runs tools (reads code, runs tests, waits for CI) and its words stay put for minutes — the step it is on and
/// since when. New words win again as soon as they come (the hub drops the step then).
nonisolated enum TaskNow: Equatable, Sendable {
    case words(String)
    case step(String, since: Date?)

    /// From the task's lead agent; nil when it has said and done nothing yet. A working agent's step comes before its
    /// words (the hub only sends a step newer than them); once it stopped, its words do (a turn cut short on a tool call).
    init?(lead: Session?, working: Bool) {
        let words = lead?.lastText?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let step = lead?.activity?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !step.isEmpty, working || words.isEmpty {
            self = .step(step, since: working ? lead?.activityAt : nil)
        } else if !words.isEmpty {
            self = .words(words)
        } else {
            return nil
        }
    }

    var text: String {
        switch self {
        case .words(let s), .step(let s, _): s
        }
    }
}

/// What a task waiting for the user asks (#3998): the first of its pending cards that says anything, in the inbox
/// Needs You row's words (`InboxAgentRow`), on one line; nil when none does.
nonisolated enum TaskAsk {
    static func line(_ interactions: [Interaction]) -> String? {
        for ix in interactions {
            let text = ix.askLine(includeToolName: false) ?? ix.summary ?? ix.questions?.first?.question ?? ""
            let line = text.split(whereSeparator: \.isNewline).map { $0.trimmingCharacters(in: .whitespaces) }
                .filter { !$0.isEmpty }.joined(separator: " ")
            if !line.isEmpty { return line }
        }
        return nil
    }

    /// A task row's line while it waits: what it asks, else the generic word.
    static func waitingLine(_ interactions: [Interaction]) -> String {
        line(interactions) ?? String(localized: "Waiting for your answer [Tasks 542ebd]")
    }
}

/// What each of an agent's running subagents is for (docs/assistant/unified-entry.md): shown under its own progress,
/// never instead of it.
nonisolated func runningSubagents(_ lead: Session?) -> [String] {
    (lead?.subagents ?? [])
        .filter(\.running)
        .map {
            let desc = $0.description?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            if !desc.isEmpty { return desc }
            let typ = $0.type?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            if !typ.isEmpty { return typ }
            return String(localized: "Subtask")
        }
}

/// A single summary line of running subagents for task cards: "Subagents running: A, B" (at most 3; "…, N in all" if more).
nonisolated func subagentsSummaryLine(_ subagents: [String]) -> String? {
    guard !subagents.isEmpty else { return nil }
    let head = subagents.prefix(3).joined(separator: String(localized: "、", comment: "Separator between names in a list"))
    if subagents.count > 3 { return String(localized: "Subagents running: \(head), \(subagents.count) in all", comment: "Running subagents: the first three names and how many in all") }
    return String(localized: "Subagents running: \(head)")
}

// MARK: - Endpoints

nonisolated struct AcceptVerificationItem: Encodable, Equatable, Sendable {
    let todoID: String
    let askedAt: String?

    enum CodingKeys: String, CodingKey {
        case todoID = "todo_id"
        case askedAt = "asked_at"
    }
}

nonisolated struct AcceptVerificationsReply: Decodable, Sendable {
    let accepted: Int
    let handled: Int
    let skipped: Int
    let failed: Int

    var verified: Int { accepted + handled }
    var remaining: Int { skipped + failed }
}

nonisolated struct TodoHandoffSourcePage: Sendable {
    let items: [Item]
    let next: Int?

    static func decode(_ data: Data, history: String?, from: Int, through: Int, end: Int) throws -> Self {
        struct Reply: Decodable {
            var items: [Item]?
            var history: String?
            var more: Bool?
        }
        let reply = try JSON.decoder.decode(Reply.self, from: data)
        if let history, !history.isEmpty, reply.history != history {
            throw APIError(status: 409, message: String(localized: "The source transcript has changed."))
        }
        let items = (reply.items ?? []).filter { (from...through).contains($0.seq) }
        let last = reply.more == true ? (items.last?.seq ?? through) : through
        return Self(items: items, next: last < end ? last + 1 : nil)
    }
}

nonisolated extension APIClient {
    struct FeedResponse: Decodable, Sendable {
        var items: [FeedItem]
        var plans: [String: TaskPlan]?
        var views: [String: ExtensionAssistantView]?
        var viewActions: [String: ExtensionViewAction]?
        var viewBlocks: [String]?
        /// nil: legacy hub; empty: the frozen recovery window is complete.
        var nextCursor: String?
        var clearFloorAt: Date?

        enum CodingKeys: String, CodingKey {
            case items, plans, views
            case nextCursor = "next_cursor", clearFloorAt = "clear_floor_at"
            case viewActions = "view_actions"
            case viewBlocks = "view_blocks"
        }
    }

    private struct PlanResponse: Decodable { var plan: TaskPlan }
    /// The list's answer: the rows, each row's `view` beside it (keyed by the row's id, not in `TodoItem`: a change to a
    /// view alone changes no fact), and the list's `counts` (#10226; docs/protocol/protocol.md, the list's row).
    nonisolated private struct TodosResponse: Decodable, Sendable {
        var todos: [TodoItem]
        var views: [String: TodoSummary] = [:]
        var counts: TodoCounts?
        var due: TodoBoardDue?
        var todoWriteSeq: UInt64?

        /// One row as listed: the to-do, and its view when it has one. A view that does not decode is no view (the row
        /// is filed by the app's own rules), never a row or a list lost.
        private struct Listed: Decodable {
            var todo: TodoItem
            var view: TodoSummary?
            enum CodingKeys: String, CodingKey { case view }
            init(from decoder: Decoder) throws {
                todo = try TodoItem(from: decoder)
                view = (try? decoder.container(keyedBy: CodingKeys.self).decodeIfPresent(TodoSummary.self, forKey: .view)) ?? nil
            }
        }
        /// The todos_v2 board, of which the app reads only `due` (#19376). A board or a `due` that does not decode, or a
        /// `due` naming no bucket this build knows, is no `due`, never a list lost.
        nonisolated private struct Board: Decodable {
            var due: TodoBoardDue?
            enum CodingKeys: String, CodingKey { case due }
            init(from decoder: Decoder) throws {
                let read = (try? decoder.container(keyedBy: CodingKeys.self).decodeIfPresent(TodoBoardDue.self, forKey: .due)) ?? nil
                due = read.flatMap { found in found.groups.contains { TodoBoardDueKey.all.contains($0.key) } ? found : nil }
            }
        }
        enum CodingKeys: String, CodingKey { case todos, counts, board, todoWriteSeq = "todo_write_seq" }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            let rows = try c.decode([Listed].self, forKey: .todos)
            todos = rows.map(\.todo)
            for row in rows { if let view = row.view { views[row.todo.id] = view } }
            counts = (try? c.decodeIfPresent(TodoCounts.self, forKey: .counts)) ?? nil
            todoWriteSeq = (try? c.decodeIfPresent(UInt64.self, forKey: .todoWriteSeq)) ?? nil
            due = ((try? c.decodeIfPresent(Board.self, forKey: .board)) ?? nil)?.due
        }
    }
    private struct ItemResponse: Decodable { var item: FeedItem }
    struct DraftDismissal: Decodable, Sendable {
        var item: FeedItem
        var dismissalID: String
        enum CodingKeys: String, CodingKey { case item, dismissalID = "dismissal_id" }
    }

    /// Resolve exactly the displayed draft, using its original text rather than local edits.
    func dismissDraft(_ id: String, original: String) async throws -> DraftDismissal {
        struct Body: Encodable { var draft: String }
        return try await post("/api/v1/assistant/feed/\(Self.pathPart(id))/dismiss", body: Body(draft: original), as: DraftDismissal.self)
    }

    /// Only the decision identified by this receipt can be undone.
    func undoDraftDismissal(_ id: String, receipt: String) async throws -> FeedItem {
        struct Body: Encodable {
            var dismissalID: String
            enum CodingKeys: String, CodingKey { case dismissalID = "dismissal_id" }
        }
        return try await post("/api/v1/assistant/feed/\(Self.pathPart(id))/undo-dismiss", body: Body(dismissalID: receipt), as: ItemResponse.self).item
    }

    /// The feature a feed read declares: the app clips the feed to its loaded history itself (ChatLines.mergeFeed), so a
    /// read without `since` gets all of it; a client that does not declare it gets the last day plus open cards (#23048).
    static let feedFullFeature = "feed_full"

    /// A conversation's feed after `since` (nil: all of it), with the plans its `plan` items name.
    func feed(conversation: String, since: Date? = nil, cursor: String? = nil, beforeClear: Bool = false) async throws -> FeedResponse {
        let id = conversation.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed.subtracting(CharacterSet(charactersIn: "/?#"))) ?? conversation
        var query: [String: String]
        if let cursor {
            query = ["cursor": cursor]
        } else {
            query = ["paginate": "1"]
            if let since { query["since"] = Self.feedTime.string(from: since) }
        }
        if beforeClear { query["before_clear"] = "1" }
        let data = try await request("GET", "/api/v1/assistant/conversations/\(id)/feed", query: query,
                                     extraHeaders: ["X-Persona-Features": Self.feedFullFeature])
        return try JSON.decoder.decode(FeedResponse.self, from: data)
    }

    /// The list. A hub advertising Core Task reads (`tasks_contracts_v1`) is read by domain: Core `/api/v1/tasks`
    /// for Agent tasks and the Personal To-dos module `/api/v1/modules/personal-todos/items` for personal rows. An older
    /// hub keeps the merged legacy `/api/v1/todos` read. Personal rows project schedule-only Core tasks are dropped, and
    /// Core wins an id present in both domains.
    func todos() async throws -> [TodoItem] {
        try await todos(etag: nil).list ?? []
    }

    /// The list, unless it is still the one tagged `etag` (a 304: nil list, #9590), its rows' views and counts, its due
    /// buckets, and its tag. On a Core 304 the Personal side is still read and returned in `personalItems`, so the Core
    /// snapshot is reused while coarse personal pushes still refresh.
    func todos(etag: String?) async throws -> TodosPage {
        guard taskContractsReadable else { return try await legacyTodos(etag: etag) }
        let answer: (data: Data?, etag: String?, headers: [String: String])
        do {
            answer = try await conditionalGet("/api/v1/tasks", query: [:], etag: etag,
                                              headers: [Self.tasksRevisionHeader])
        } catch let error where TaskRouteFallback.isUnavailable(error) {
            return try await legacyTodos(etag: etag)
        }
        let coreRevision = answer.headers[Self.tasksRevisionHeader]
        guard let data = answer.data else {
            let personal = try await personalTodosForList()
            return TodosPage(list: nil, due: personal?.due, etag: answer.etag, revision: coreRevision,
                             personalItems: personal?.items)
        }
        let read = try await Task.detached(priority: .userInitiated) { try JSON.decoder.decode(CoreTaskListWire.self, from: data) }.value
        var combined = read.tasks.map { $0.todo() }
        var seen = Set(combined.map(\.id))
        let personal = try await personalTodosForList()
        for item in personal?.items ?? [] where item.scheduleOnly != true && seen.insert(item.id).inserted {
            combined.append(item)
        }
        let counts = read.counts.map {
            TodoCounts(open: $0.open ?? 0, needsYou: $0.needsYou ?? 0,
                       inProgress: max(0, ($0.open ?? 0) - ($0.needsYou ?? 0)))
        }
        return TodosPage(list: combined, counts: counts, due: personal?.due, etag: answer.etag,
                         revision: coreRevision, writeSeq: nil)
    }

    private func personalTodosForList() async throws -> (items: [TodoItem], due: TodoBoardDue?)? {
        let route = taskRouteFeatures.personalTodosRoute
        if route == .disabled { return (items: [], due: nil) }
        guard route == .module else { return nil }
        let targets: [(api: APIClient, stamp: String?)]
        if let managerID, !managerID.isEmpty {
            targets = [(self, managerID)]
        } else if !managerTaskRouteFeatures.isEmpty {
            let ids = managerTaskRouteFeatures.keys.sorted()
            targets = ids.compactMap { id in
                guard managerTaskRouteFeatures[id]?.personalTodosRoute == .module else { return nil }
                let api = id == taskRouteDefaultManager ? self.manager(nil) : manager(id)
                return (api, ids.count > 1 ? id : nil)
            }
        } else {
            targets = [(self, nil)]
        }
        var items: [TodoItem] = []
        var due: TodoBoardDue?
        var fresh = false
        for target in targets {
            do {
                let reply = try await target.api.getDecodedOffMain("/api/v1/modules/personal-todos/items", as: PersonalTodoListWire.self)
                fresh = true
                if let d = reply.due { due = d }
                for wire in reply.items ?? [] {
                    guard wire.scheduleOnly != true else { continue }
                    items.append(wire.todo(manager: target.stamp))
                }
            } catch is CancellationError {
                throw CancellationError()
            } catch {
                continue
            }
        }
        return fresh ? (items, due) : nil
    }

    private func legacyTodos(etag: String?) async throws -> TodosPage {
        let answer = try await conditionalGet("/api/v1/todos", query: [:], etag: etag,
                                              headers: [Self.todoRevisionHeader, Self.todoWriteSeqHeader])
        let writeSeq = answer.headers[Self.todoWriteSeqHeader].flatMap { UInt64($0) }
        guard let data = answer.data else {
            return TodosPage(list: nil, etag: answer.etag, revision: answer.headers[Self.todoRevisionHeader], writeSeq: writeSeq)
        }
        let read = try await Task.detached(priority: .userInitiated) { try JSON.decoder.decode(TodosResponse.self, from: data) }.value
        return TodosPage(list: read.todos, views: read.views, counts: read.counts, due: read.due, etag: answer.etag,
                         revision: answer.headers[Self.todoRevisionHeader], writeSeq: writeSeq ?? read.todoWriteSeq)
    }

    /// The headers a capable hub tags the to-do list and its revision with (#13804).
    static let todoRevisionHeader = "X-Persona-Todos-Revision"
    static let todoWriteSeqHeader = "X-Persona-Todo-Write-Seq"
    /// The Core Task list and revision tag header (#34278).
    static let tasksRevisionHeader = "X-Persona-Tasks-Revision"

    /// The hub-wide to-do revision: Core `GET /api/v1/tasks/revision` (`X-Persona-Tasks-Revision`) when the hub
    /// advertises Task contracts, else the legacy `/api/v1/todos/revision`. Whether it is still `known` (a 304).
    func todoRevision(known: String) async throws -> TodoRevisionAnswer {
        if taskContractsReadable {
            do {
                let answer = try await conditionalGet("/api/v1/tasks/revision", query: [:], etag: known,
                                                      header: Self.tasksRevisionHeader)
                guard let data = answer.data else { return .unchanged }
                nonisolated struct Revision: Decodable { var revision: String }
                return .changed(answer.header ?? answer.etag
                    ?? (try? JSON.decoder.decode(Revision.self, from: data))?.revision)
            } catch let error where TaskRouteFallback.isUnavailable(error) {
                // Older hub whose Core read route is missing: ask the legacy revision below.
            }
        }
        let answer = try await conditionalGet("/api/v1/todos/revision", query: [:], etag: known, header: Self.todoRevisionHeader)
        guard let data = answer.data else { return .unchanged }
        nonisolated struct Revision: Decodable { var revision: String }
        return .changed(answer.header ?? answer.etag ?? (try? JSON.decoder.decode(Revision.self, from: data))?.revision)
    }

    /// Previews resolved launch permissions for each task before any task, worktree, or session is created.
    func previewPlanPermissions(_ id: String, edits: [PlanTask]? = nil, skipIndices: [Int]? = nil,
                                allowOverlapIndices: [Int]? = nil) async throws -> PlanPermissionReview {
        struct Body: Encodable {
            var tasks: [PlanTask]?
            var skipIndices: [Int]?
            var allowOverlapIndices: [Int]?
            enum CodingKeys: String, CodingKey {
                case tasks
                case skipIndices = "skip_indices"
                case allowOverlapIndices = "allow_overlap_indices"
            }
        }
        let body = Body(tasks: edits,
                        skipIndices: skipIndices?.isEmpty == false ? skipIndices : nil,
                        allowOverlapIndices: allowOverlapIndices?.isEmpty == false ? allowOverlapIndices : nil)
        return try await post("/api/v1/task-plans/\(id)/permission-preview", body: body, as: PlanPermissionReview.self)
    }

    /// Starts an open plan (or resumes deferred tasks); `edits` replace the fields the user changed (by index),
    /// `remember` lets this kind start without asking next time. `scheduleGrant` (#8045) lets the scheduled task whose
    /// run planned it start this kind by itself from now on: sent only when set, so a hub before it never sees the key.
    /// When `permissions` is provided, posts to `/permission-start` with the reviewed snapshot.
    func startPlan(_ id: String, edits: [PlanTask]? = nil, remember: Bool = false, scheduleGrant: Bool = false,
                   permissions: [TaskPermissionPreview]? = nil, startReadyOnly: Bool = false,
                   confirmUnverified: [Int] = []) async throws -> TaskPlan {
        struct Body: Encodable {
            var tasks: [PlanTask]?
            var remember: Bool
            var scheduleGrant: Bool?
            var permissions: [TaskPermissionPreview]?
            var startReadyOnly: Bool?
            /// Rows the owner starts on their own confirmation although their permission is unverified (owner_confirmable).
            var confirmUnverified: [Int]?
            enum CodingKeys: String, CodingKey {
                case tasks, remember, permissions
                case scheduleGrant = "schedule_grant"
                case startReadyOnly = "start_ready_only"
                case confirmUnverified = "confirm_unverified"
            }
        }
        let body = Body(tasks: edits, remember: remember, scheduleGrant: scheduleGrant ? true : nil,
                        permissions: permissions, startReadyOnly: startReadyOnly ? true : nil,
                        confirmUnverified: confirmUnverified.isEmpty ? nil : confirmUnverified)
        let operation = permissions != nil ? "permission-start" : "start"
        return try await post("/api/v1/task-plans/\(id)/\(operation)", body: body, as: PlanResponse.self).plan
    }

    func dismissPlan(_ id: String) async throws -> TaskPlan {
        try await post("/api/v1/task-plans/\(id)/dismiss", as: PlanResponse.self).plan
    }

    /// The Accept button of a `brief` item's to-do to verify (#2320; the to-do rows' one too, #2056): `askedAt` is the round's
    /// ask as the hub sent it. A 409 means that round is over (asked again since, or already verified).
    /// A decision (#3804) is answered through the same route: `option` is the label of the option chosen (the
    /// recommended one is the plain OK), `response` one of the fixed answers (`TodoAsk.Response`); neither is sent
    /// for the plain accept, so an older hub sees the body it always did.
    /// The answer says what the task's Agent still runs once a plain accept closed it (#25811); nil otherwise.
    @discardableResult
    func acceptTodo(_ id: String, askedAt: String, option: String? = nil, response: String? = nil,
                    executionMode: String? = nil, executionRevision: String? = nil) async throws -> StillRunningWork? {
        struct Body: Encodable {
            var askedAt: String
            var option: String?
            var response: String?
            var executionMode: String?
            var executionRevision: String?
            enum CodingKeys: String, CodingKey {
                case option, response
                case askedAt = "asked_at"
                case executionMode = "execution_mode"
                case executionRevision = "execution_revision"
            }
        }
        struct Reply: Decodable {
            var stillRunning: StillRunningWork?
            enum CodingKeys: String, CodingKey { case stillRunning = "still_running" }
        }
        // An older hub's plain acceptance (`acceptTryFromApp`) can block up to 45 s on `confirmOwnerTaskClose` while
        // waiting for the owner to confirm closing active Agent work, so wait past the server's confirmation window; a hub
        // since #25875 closes it at once and says what still runs.
        let body = Body(askedAt: askedAt, option: option, response: response,
                        executionMode: executionMode, executionRevision: executionRevision)
        let data = try await TaskRouteFallback.write(canonical: taskWriteRoutes) {
            try await request("POST", "/api/v1/tasks/\(Self.pathPart(id))/accept", body: body, timeout: Self.todoCloseConfirmWait)
        } legacy: {
            try await request("POST", "/api/v1/todos/\(Self.pathPart(id))/accept", body: body, timeout: Self.todoCloseConfirmWait)
        }
        return (try? JSON.decoder.decode(Reply.self, from: data))?.stillRunning.flatMap { $0.isSaid ? $0 : nil }
    }

    /// Accepts the displayed verification rounds in the main conversation (#21863).
    func acceptVerifications(conversation: String, items: [AcceptVerificationItem]) async throws -> AcceptVerificationsReply {
        struct Body: Encodable {
            let conversation: String
            let items: [AcceptVerificationItem]
        }
        let body = Body(conversation: conversation, items: items)
        let client = manager(managerID ?? shownManager)
        func send(_ path: String) async throws -> AcceptVerificationsReply {
            try await client.post(path, body: body, timeout: Self.todoCloseConfirmWait, as: AcceptVerificationsReply.self)
        }
        return try await TaskRouteFallback.twinWrite(canonical: client.taskWriteRoutes) {
            try await send("/api/v1/tasks/accept-verifications")
        } legacy: {
            try await send("/api/v1/todos/accept-verifications")
        }
    }

    /// Don't handle on a decision row (`decision_review`, docs/protocol/protocol.md): the round `reviewAt` stays hidden from
    /// Needs You until it changes, nothing else on the task does. The answer carries the receipt Undo needs. A 409 means that
    /// round is over (the task moved on, or it was dismissed already).
    func dismissDecision(_ id: String, reviewAt: String) async throws -> DecisionReview {
        struct Body: Encodable {
            var reviewAt: String
            enum CodingKeys: String, CodingKey { case reviewAt = "review_at" }
        }
        let body = Body(reviewAt: reviewAt)
        return try await TaskRouteFallback.write(canonical: taskWriteRoutes) {
            try await post("/api/v1/tasks/\(Self.pathPart(id))/decision-dismiss", body: body, as: DecisionReview.self)
        } legacy: {
            try await post("/api/v1/todos/\(Self.pathPart(id))/decision-dismiss", body: body, as: DecisionReview.self)
        }
    }

    /// Undo of Don't handle: only the dismissal this receipt names.
    func undoDecisionDismissal(_ id: String, reviewAt: String, receipt: String) async throws {
        struct Body: Encodable {
            var reviewAt: String
            var dismissalID: String
            enum CodingKeys: String, CodingKey { case reviewAt = "review_at", dismissalID = "dismissal_id" }
        }
        let body = Body(reviewAt: reviewAt, dismissalID: receipt)
        _ = try await TaskRouteFallback.write(canonical: taskWriteRoutes) {
            try await post("/api/v1/tasks/\(Self.pathPart(id))/decision-undo-dismiss", body: body)
        } legacy: {
            try await post("/api/v1/todos/\(Self.pathPart(id))/decision-undo-dismiss", body: body)
        }
    }

    /// Retry on a task whose agent did not start, Continue on one a model error cut off (`POST /api/v1/todos/{id}/retry`): the
    /// hub starts it again and answers with the todo. 409: it is not a task that can be retried now (or its machine is
    /// offline).
    func retryTodo(_ id: String, launcher: String? = nil) async throws -> TodoItem {
        struct Body: Encodable { var launcher: String }
        struct Response: Decodable { var todo: TodoItem }
        func send(_ path: String) async throws -> TodoItem {
            if let launcher {
                return try await post(path, body: Body(launcher: launcher), as: Response.self).todo
            }
            // Ordinary Retry stays genuinely bodyless, including on a hub that also takes launcher overrides. `post`
            // would turn a nil body into `{}`, so this branch goes through `request` directly.
            return try JSON.decoder.decode(Response.self, from: await request("POST", path)).todo
        }
        return try await TaskRouteFallback.write(canonical: taskWriteRoutes) {
            try await send("/api/v1/tasks/\(Self.pathPart(id))/retry")
        } legacy: {
            try await send("/api/v1/todos/\(Self.pathPart(id))/retry")
        }
    }

    /// Answers a planned task's shell startup question; the hub restarts that task in the kept terminal tab.
    func answerTaskStart(_ id: String, choice: String) async throws -> TodoItem? {
        struct Body: Encodable { var choice: String }
        struct Response: Decodable { var todo: TodoItem? }
        let body = Body(choice: choice)
        return try await TaskRouteFallback.write(canonical: taskWriteRoutes) {
            try await post("/api/v1/tasks/\(Self.pathPart(id))/start/answer", body: body, as: Response.self).todo
        } legacy: {
            try await post("/api/v1/todos/\(Self.pathPart(id))/start/answer", body: body, as: Response.self).todo
        }
    }

    func todoHandoffRecords(_ todoID: String) async throws -> [TodoContextHandoff] {
        struct Reply: Decodable, Sendable { var handoffs: [TodoContextHandoff]? }
        return try await TaskRouteFallback.read(canonical: taskWriteRoutes) {
            try await getDecodedOffMain("/api/v1/tasks/\(Self.pathPart(todoID))/handoffs", as: Reply.self).handoffs ?? []
        } legacy: {
            try await getDecodedOffMain("/api/v1/todos/\(Self.pathPart(todoID))/handoffs", as: Reply.self).handoffs ?? []
        }
    }

    func submitTodoHandoff(_ todoID: String, _ body: TodoHandoffRequest) async throws -> TodoContextHandoff? {
        struct Reply: Decodable, Sendable { var handoff: TodoContextHandoff? }
        func decode(_ data: Data) async throws -> TodoContextHandoff? {
            try await Task.detached(priority: .userInitiated) {
                try JSON.decoder.decode(Reply.self, from: data).handoff
            }.value
        }
        do {
            let data = try await TaskRouteFallback.write(canonical: taskWriteRoutes) {
                try await request("POST", "/api/v1/tasks/\(Self.pathPart(todoID))/handoffs", body: body, timeout: 90)
            } legacy: {
                try await request("POST", "/api/v1/todos/\(Self.pathPart(todoID))/handoff", body: body, timeout: 90)
            }
            return try await decode(data)
        } catch let error as APIError {
            // A refused launch can already have a persisted handoff with a rejected delivery receipt.
            guard !body.preview, let data = error.rawBody, let record = try? await decode(data),
                  record.operationID.flatMap(UUID.init(uuidString:)) == body.operationID,
                  record.deliveryStatus != nil else { throw error }
            return record
        }
    }

    /// Uses the record's source and sequence bounds. A recycled source session must not reveal its new transcript.
    func todoHandoffSource(_ range: HandoffSourceRange, from: Int) async throws -> TodoHandoffSourcePage {
        guard from > 0, from >= range.fromSeq, from <= range.toSeq, !range.machineID.isEmpty, !range.sessionID.isEmpty else {
            return TodoHandoffSourcePage(items: [], next: nil)
        }
        let through = from + min(19, range.toSeq - from)
        let key = SessionKey(group: group, machineID: range.machineID, sessionID: range.sessionID)
        var query = ["from_seq": String(from), "through_seq": String(through), "lazy_images": "1"]
        if let history = range.history, !history.isEmpty { query["history"] = history }
        let data = try await request("GET", sessionAPIPath(key) + "/items", query: query)
        return try await Task.detached(priority: .userInitiated) {
            try TodoHandoffSourcePage.decode(data, history: range.history, from: from, through: through, end: range.toSeq)
        }.value
    }

    /// The Handled button of a question that can wait (a `brief` item's `later` row). A 409 means it is not in the queue any
    /// more (handled before, its to-do ended, or 7 days).
    func laterHandled(_ id: String) async throws {
        _ = try await post("/api/v1/later/\(Self.pathPart(id))/handled")
    }

    private static func pathPart(_ id: String) -> String {
        id.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed.subtracting(CharacterSet(charactersIn: "/?#"))) ?? id
    }

    /// The conversation's Today card for the user's day (made on the first call of the day).
    func today(conversation: String) async throws -> FeedItem {
        let id = conversation.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? conversation
        return try await post("/api/v1/assistant/conversations/\(id)/today", as: ItemResponse.self).item
    }

    struct TrustKind: Decodable, Hashable, Sendable {
        var key: String
        var machine: String
        var cwd: String
        var readonly: Bool
    }
    private struct TrustResponse: Decodable { var kinds: [TrustKind] }

    /// The kinds of tasks remembered with Start These Directly.
    func taskTrust() async throws -> [TrustKind] { try await get("/api/v1/task-trust", as: TrustResponse.self).kinds }

    func forgetTrust(_ key: String) async throws {
        _ = try await request("DELETE", "/api/v1/task-trust", query: ["key": key])
    }

    /// Sends text straight to a task's agent; the answer is the conversation's new `routed` item.
    func route(conversation: String, todoID: String, text: String) async throws -> FeedItem {
        struct Body: Encodable {
            var todoID: String
            var text: String
            enum CodingKeys: String, CodingKey { case text, todoID = "todo_id" }
        }
        let id = conversation.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? conversation
        return try await post("/api/v1/assistant/conversations/\(id)/route", body: Body(todoID: todoID, text: HubNaming.outbound(text, canonical: personaNaming)), as: ItemResponse.self).item
    }

    nonisolated(unsafe) private static let feedTime: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }()
}
