import Foundation
import PersonaWire

// A task the main conversation supervises (#3124, docs/assistant/unified-entry.md ("Supervision")): what done means, where its review
// stands, the reviews so far and what its agent last reported (#5112). Only such todos carry `supervision`; an older hub
// sends none. Mirrors web/src/lib/supervision.ts.

/// A todo's `supervision` (docs/protocol/protocol.md, Todo). Decoded leniently: missing fields take their empty value, a review
/// or a progress that does not decode is left out; `TodoItem` drops a supervision that does not decode at all.
nonisolated struct TaskSupervision: Codable, Hashable, Sendable {
    /// Optional typed evidence attached to a criterion or review check (schema/wire/criterion-evidence.schema.json).
    nonisolated struct Artifact: Codable, Hashable, Sendable {
        var kind: String
        var url: String?
        var path: String?
        var machineID: String?
        var label: String?
        var headOID: String?
        var build: String?
        var currentBuild: String?
        var stale: Bool?
        var observedState: String?
        var observedAt: String?

        enum CodingKeys: String, CodingKey {
            case kind, url, path, label, build, stale
            case machineID = "machine_id", headOID = "head_oid", currentBuild = "current_build",
                 observedState = "observed_state", observedAt = "observed_at"
        }

        init(kind: String, url: String? = nil, path: String? = nil, machineID: String? = nil, label: String? = nil,
             headOID: String? = nil, build: String? = nil, currentBuild: String? = nil, stale: Bool? = nil,
             observedState: String? = nil, observedAt: String? = nil) {
            self.kind = kind
            self.url = url
            self.path = path
            self.machineID = machineID
            self.label = label
            self.headOID = headOID
            self.build = build
            self.currentBuild = currentBuild
            self.stale = stale
            self.observedState = observedState
            self.observedAt = observedAt
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            kind = try c.decodeIfPresent(String.self, forKey: .kind) ?? ""
            url = try? c.decodeIfPresent(String.self, forKey: .url)
            path = try? c.decodeIfPresent(String.self, forKey: .path)
            machineID = try? c.decodeIfPresent(String.self, forKey: .machineID)
            label = try? c.decodeIfPresent(String.self, forKey: .label)
            headOID = try? c.decodeIfPresent(String.self, forKey: .headOID)
            build = try? c.decodeIfPresent(String.self, forKey: .build)
            currentBuild = try? c.decodeIfPresent(String.self, forKey: .currentBuild)
            stale = try? c.decodeIfPresent(Bool.self, forKey: .stale)
            observedState = try? c.decodeIfPresent(String.self, forKey: .observedState)
            observedAt = try? c.decodeIfPresent(String.self, forKey: .observedAt)
        }
    }

    /// Read-only acceptance evidence for one criterion; the retired criterion-review route is no longer written.
    nonisolated struct CriterionReview: Codable, Hashable, Sendable {
        var revision: String
        var actions: [String]

        init(revision: String, actions: [String] = []) {
            self.revision = revision
            self.actions = actions
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            revision = (try? c.decodeIfPresent(String.self, forKey: .revision)) ?? ""
            actions = (try? c.decodeIfPresent([String].self, forKey: .actions)) ?? []
        }
    }

    /// Latest status and typed evidence for one `done_when` entry (`supervision.criteria`).
    nonisolated struct Criterion: Codable, Hashable, Sendable {
        var criterion: String
        var state: String
        var evidence: String?
        var artifacts: [Artifact]
        var review: CriterionReview?
        var returnReason: String?
        var returnPending: Bool

        enum CodingKeys: String, CodingKey {
            case criterion, state, evidence, artifacts, review
            case returnReason = "return_reason", returnPending = "return_pending"
        }

        init(criterion: String, state: String = "pending", evidence: String? = nil, artifacts: [Artifact] = [],
             review: CriterionReview? = nil, returnReason: String? = nil, returnPending: Bool = false) {
            self.criterion = criterion
            self.state = state
            self.evidence = evidence
            self.artifacts = artifacts
            self.review = review
            self.returnReason = returnReason
            self.returnPending = returnPending
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            criterion = (try? c.decodeIfPresent(String.self, forKey: .criterion)) ?? ""
            state = (try? c.decodeIfPresent(String.self, forKey: .state)) ?? "pending"
            evidence = try? c.decodeIfPresent(String.self, forKey: .evidence)
            artifacts = (try? c.decodeIfPresent([Artifact].self, forKey: .artifacts)) ?? []
            review = (try? c.decodeIfPresent(CriterionReview.self, forKey: .review)) ?? nil
            returnReason = try? c.decodeIfPresent(String.self, forKey: .returnReason)
            returnPending = (try? c.decodeIfPresent(Bool.self, forKey: .returnPending)) ?? false
        }
    }

    /// One criterion as a review judged it.
    nonisolated struct Check: Codable, Hashable, Sendable {
        var criterion: String
        var met: Bool
        var evidence: String?
        var artifacts: [Artifact]

        init(criterion: String, met: Bool, evidence: String? = nil, artifacts: [Artifact] = []) {
            self.criterion = criterion
            self.met = met
            self.evidence = evidence
            self.artifacts = artifacts
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            criterion = try c.decodeIfPresent(String.self, forKey: .criterion) ?? ""
            met = (try? c.decodeIfPresent(Bool.self, forKey: .met)) ?? false
            evidence = try? c.decodeIfPresent(String.self, forKey: .evidence)
            artifacts = (try? c.decodeIfPresent([Artifact].self, forKey: .artifacts)) ?? []
        }
    }

    /// One review by the supervisor: accepted, rework, needs_user or cancelled.
    nonisolated struct Review: Codable, Hashable, Sendable {
        var at: Date?
        var verdict: String
        var round: Int?
        var checks: [Check]
        var note: String?
        var reason: String?
        var link: String?
        var links: [TodoCardLink]?

        init(at: Date? = nil, verdict: String, round: Int? = nil, checks: [Check] = [], note: String? = nil,
             reason: String? = nil, link: String? = nil, links: [TodoCardLink]? = nil) {
            self.at = at
            self.verdict = verdict
            self.round = round
            self.checks = checks
            self.note = note
            self.reason = reason
            self.link = link
            self.links = links
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            at = try? c.decodeIfPresent(Date.self, forKey: .at)
            verdict = try c.decodeIfPresent(String.self, forKey: .verdict) ?? ""
            round = try? c.decodeIfPresent(Int.self, forKey: .round)
            checks = (try? c.decodeIfPresent([Check].self, forKey: .checks)) ?? []
            note = try? c.decodeIfPresent(String.self, forKey: .note)
            reason = try? c.decodeIfPresent(String.self, forKey: .reason)
            link = try? c.decodeIfPresent(String.self, forKey: .link)
            links = (try? c.decodeIfPresent([TodoCardLink].self, forKey: .links)) ?? nil
        }
    }

    /// Its agent's latest report to the supervisor (report_to_supervisor): the step of how many (0 or absent: not
    /// said) and what it said in a line.
    nonisolated struct Progress: Codable, Hashable, Sendable {
        var kind: String
        var step: Int?
        var steps: Int?
        var text: String
        var at: Date?

        init(kind: String, step: Int? = nil, steps: Int? = nil, text: String, at: Date? = nil) {
            self.kind = kind
            self.step = step
            self.steps = steps
            self.text = text
            self.at = at
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            kind = try c.decodeIfPresent(String.self, forKey: .kind) ?? ""
            step = try? c.decodeIfPresent(Int.self, forKey: .step)
            steps = try? c.decodeIfPresent(Int.self, forKey: .steps)
            text = try c.decodeIfPresent(String.self, forKey: .text) ?? ""
            at = try? c.decodeIfPresent(Date.self, forKey: .at)
        }
    }

    /// Durable acceptance recheck request recorded when delivery changed after supervision review.
    nonisolated struct AcceptanceRecheck: Codable, Hashable, Sendable {
        var reason: String
        var requestedAt: Date?
        var queued: Bool

        enum CodingKeys: String, CodingKey {
            case reason, queued
            case requestedAt = "requested_at"
        }

        init(reason: String, requestedAt: Date? = nil, queued: Bool) {
            self.reason = reason
            self.requestedAt = requestedAt
            self.queued = queued
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            reason = try c.decodeIfPresent(String.self, forKey: .reason) ?? "delivery"
            requestedAt = try? c.decodeIfPresent(Date.self, forKey: .requestedAt)
            queued = (try? c.decodeIfPresent(Bool.self, forKey: .queued)) ?? false
        }

        var localizedReason: String {
            switch reason {
            case "repository": String(localized: "Delivery associations changed [Acceptance Recheck]")
            case "links": String(localized: "Delivery links changed [Acceptance Recheck]")
            case "completion": String(localized: "Completion requirements changed [Acceptance Recheck]")
            default: String(localized: "Delivery changed [Acceptance Recheck]")
            }
        }

        var headline: String {
            String(localized: "Returned to supervisor: \(localizedReason) [Acceptance Recheck]")
        }

        var queueDetail: String {
            queued
                ? String(localized: "The review request is queued for your supervisor. Pass will be available after a fresh review. [Acceptance Recheck]")
                : String(localized: "The request is waiting to send and will retry automatically. Pass will be available after a fresh review. [Acceptance Recheck]")
        }

        static var waitingBadge: String {
            String(localized: "Returned to supervisor [Acceptance Recheck]")
        }

        static var loadingHeadline: String {
            String(localized: "Checking the review request status… [Acceptance Recheck]")
        }
    }

    var supervisor: String
    var doneWhen: [String]
    /// Per-criterion latest state, typed artifacts, and review actions (`supervision.criteria`); empty on older hubs.
    var criteria: [Criterion]
    /// 0 or nil: not given.
    var expectMinutes: Int?
    /// The hub's state: "" going on, pending_review, rework, needs_user, accepted, cancelled.
    var state: String
    var round: Int
    var reviews: [Review]
    var updatedAt: Date?
    /// When the task entered `pending_review`; nil in every other state, and from an older hub.
    var pendingSince: Date?
    var progress: Progress?
    /// Latest independent automatic code review run (#2173); nil when none ran or malformed.
    var autoReview: AutoReview?
    /// Wire-only projection derived from `autoReview.state == "running"`.
    var autoReviewRunning: Bool?
    /// Durable acceptance recheck waiting on the assigned supervisor; nil when none is pending.
    var acceptanceRecheck: AcceptanceRecheck?

    enum CodingKeys: String, CodingKey {
        case supervisor, criteria, state, round, reviews, progress
        case doneWhen = "done_when", expectMinutes = "expect_minutes", updatedAt = "updated_at", pendingSince = "pending_since"
        case autoReview = "auto_review", autoReviewRunning = "auto_review_running"
        case acceptanceRecheck = "acceptance_recheck"
    }

    init(supervisor: String = "", doneWhen: [String] = [], expectMinutes: Int? = nil, state: String = "", round: Int = 0,
         reviews: [Review] = [], updatedAt: Date? = nil, pendingSince: Date? = nil, progress: Progress? = nil,
         autoReview: AutoReview? = nil, autoReviewRunning: Bool? = nil, criteria: [Criterion] = [],
         acceptanceRecheck: AcceptanceRecheck? = nil) {
        self.supervisor = supervisor
        self.doneWhen = doneWhen
        self.criteria = criteria
        self.expectMinutes = expectMinutes
        self.state = state
        self.round = round
        self.reviews = reviews
        self.updatedAt = updatedAt
        self.pendingSince = pendingSince
        self.progress = progress
        self.autoReview = autoReview
        self.autoReviewRunning = autoReviewRunning
        self.acceptanceRecheck = acceptanceRecheck
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        supervisor = try c.decodeIfPresent(String.self, forKey: .supervisor) ?? ""
        doneWhen = try c.decodeIfPresent([String].self, forKey: .doneWhen) ?? []
        criteria = (try? c.decodeIfPresent([Criterion].self, forKey: .criteria)) ?? []
        expectMinutes = try? c.decodeIfPresent(Int.self, forKey: .expectMinutes)
        state = try c.decodeIfPresent(String.self, forKey: .state) ?? ""
        round = (try? c.decodeIfPresent(Int.self, forKey: .round)) ?? 0
        reviews = (try? c.decodeIfPresent([Review].self, forKey: .reviews)) ?? []
        updatedAt = try? c.decodeIfPresent(Date.self, forKey: .updatedAt)
        pendingSince = try? c.decodeIfPresent(Date.self, forKey: .pendingSince)
        progress = try? c.decodeIfPresent(Progress.self, forKey: .progress)
        autoReview = (try? c.decodeIfPresent(AutoReview.self, forKey: .autoReview)) ?? nil
        autoReviewRunning = try? c.decodeIfPresent(Bool.self, forKey: .autoReviewRunning)
        acceptanceRecheck = (try? c.decodeIfPresent(AcceptanceRecheck.self, forKey: .acceptanceRecheck)) ?? nil
    }

    /// The latest review, if any.
    var latestReview: Review? { reviews.last }

    /// Whether its acceptance still stands: the latest review accepted it and no review came since. That holds even
    /// when the hub reopened the task because its agent was sent more work (#3156, docs/assistant/todo-status-sop.md
    /// "Accepted tasks"): it is accepted until a newer review says otherwise.
    var acceptanceStands: Bool { state == "accepted" && latestReview?.verdict == "accepted" }

    /// Each criterion with how the latest review that judged it found it; criteria a review judged that are not in
    /// `doneWhen` (a task given none) follow, in the order they were first judged. Once the acceptance stands, a
    /// criterion no review judged (one added after it) is `unchecked`, not open: nothing waits on it any more.
    var checklist: [ReviewCheckItem] {
        let settled = acceptanceStands
        var latest: [String: Check] = [:]
        var order: [String] = []
        for r in reviews {
            for c in r.checks {
                if latest[c.criterion] == nil { order.append(c.criterion) }
                latest[c.criterion] = c
            }
        }
        func evidence(_ c: Check?) -> String? {
            guard let e = c?.evidence?.trimmingCharacters(in: .whitespacesAndNewlines), !e.isEmpty else { return nil }
            return e
        }
        var out: [ReviewCheckItem] = []
        var seen = Set<String>()
        for criterion in doneWhen {
            seen.insert(criterion)
            let c = latest[criterion]
            out.append(ReviewCheckItem(criterion: criterion, mark: c.map { $0.met ? .met : .missing } ?? (settled ? .unchecked : .open), evidence: evidence(c)))
        }
        for criterion in order where !seen.contains(criterion) {
            let c = latest[criterion]
            out.append(ReviewCheckItem(criterion: criterion, mark: c?.met == true ? .met : .missing, evidence: evidence(c)))
        }
        return out
    }

    /// "2/3": criteria met of all, for a chip; "" without criteria. Criteria left unchecked by a standing acceptance
    /// are not counted (an accepted task reads "5/5", not "5/8").
    var checkCount: String {
        let list = checklist.filter { $0.mark != .unchecked }
        guard !list.isEmpty else { return "" }
        return "\(list.filter { $0.mark == .met }.count)/\(list.count)"
    }

    /// "Step 3/5 · …", "Asked Persona: …": the agent's latest report in a line; nil when it has none.
    var progressLine: String? {
        guard let p = progress, !p.text.isEmpty else { return nil }
        return ReviewText.reportLine(kind: p.kind, text: p.text, step: p.step, steps: p.steps)
    }
}

/// The review state that holds now (`TodoItem.reviewState`).
nonisolated enum ReviewState: String, Sendable {
    case ongoing = "", pendingReview = "pending_review", userCheck = "user_check", rework, needsUser = "needs_user", accepted, cancelled
}

/// How a review state is colored: pending / rework caution, needs_user danger, accepted positive, the rest neutral.
nonisolated enum ReviewTone: Sendable {
    case caution, danger, positive, neutral
}

/// A supervised task's chip: its state in words, its tone, and the criteria met ("1/2", "" without criteria).
nonisolated struct ReviewBadge: Hashable, Sendable {
    var label: String
    var tone: ReviewTone
    var count: String

    /// "Rework round 1 · 1/2", or the label alone without criteria.
    var text: String { count.isEmpty ? label : "\(label) · \(count)" }

    /// What a task's row among the tasks in progress says while its supervisor's review is under way and not yet the
    /// owner's (docs/assistant/unified-entry.md "Needs you and In progress"); "Awaiting review" is the owner's.
    static var supervisorReview: String { String(localized: "Supervisor reviewing") }
}

/// One criterion's line in the checklist.
nonisolated struct ReviewCheckItem: Hashable, Sendable {
    /// `unchecked`: added after an acceptance that still stands; no review judged it and none waits on it.
    enum Mark: Sendable { case met, missing, open, unchecked }
    var criterion: String
    var mark: Mark
    var evidence: String?
}

nonisolated extension TodoItem {
    /// The review state that holds now: a cancelled task reopened goes on again; an accepted one stays accepted while
    /// its acceptance stands (`TaskSupervision.acceptanceStands`, #3156).
    var reviewState: ReviewState? {
        guard let supervision else { return nil }
        let st = ReviewState(rawValue: supervision.state) ?? .ongoing
        if doneAt != nil, st == .userCheck { return .accepted }
        if doneAt == nil, st == .accepted, !supervision.acceptanceStands { return .ongoing }
        if doneAt == nil, st == .cancelled { return .ongoing }
        return st
    }

    /// Its supervisor's acceptance still stands (see `TaskSupervision.acceptanceStands`).
    var acceptanceStands: Bool { supervision?.acceptanceStands == true }

    /// Its review's chip; nil for a task that is not supervised.
    var reviewBadge: ReviewBadge? {
        guard let supervision, let state = reviewState else { return nil }
        let (label, tone): (String, ReviewTone) = switch state {
        case .pendingReview: (String(localized: "Awaiting review"), .caution)
        case .userCheck:
            if supervision.acceptanceRecheck != nil {
                (TaskSupervision.AcceptanceRecheck.waitingBadge, .caution)
            } else {
                (String(localized: "Awaiting your verification"), .caution)
            }
        case .rework: (ReviewText.rework(round: supervision.round), .caution)
        case .needsUser: (String(localized: "Needs your call"), .danger)
        case .accepted: (String(localized: "Accepted"), .positive)
        case .cancelled: (String(localized: "Canceled"), .neutral)
        case .ongoing: (String(localized: "Supervised"), .neutral)
        }
        return ReviewBadge(label: label, tone: tone, count: supervision.checkCount)
    }

    /// Its supervisor closed it after reviewing the work (done_by review); reopening undoes it.
    var reviewDone: Bool { doneAt != nil && doneBy == "review" }

    /// Why the hub closed it (auto-complete or a review), when it did.
    var closedReason: String? {
        guard isCancelled || autoDone || reviewDone else { return nil }
        let text = isCancelled ? cancellationReason : doneReason
        guard let r = text?.trimmingCharacters(in: .whitespacesAndNewlines), !r.isEmpty else { return nil }
        return r
    }
}

/// The words of reviews and reports, shared by the card, the todo pages and the feed.
nonisolated enum ReviewText {
    static func rework(round: Int) -> String {
        let n = max(round, 1)
        return String(localized: "Rework round \(n)")
    }

    /// A review in the conversation's feed (kind `review`), in a line.
    static func verdict(_ verdict: String, round: Int?) -> String {
        switch verdict {
        case "accepted": String(localized: "Accepted")
        case "rework": rework(round: round ?? 1)
        case "needs_user": String(localized: "Needs your call")
        case "cancelled": String(localized: "Canceled")
        default: String(localized: "Review")
        }
    }

    /// A report (on a card, or a feed item of kind `report`) in a line.
    static func reportLine(kind: String, text: String, step: Int? = nil, steps: Int? = nil) -> String {
        switch kind {
        case "question": return String(localized: "Asked Persona: \(text)")
        case "blocked": return String(localized: "Stuck: \(text)")
        case "done": return String(localized: "Says it is done: \(text)")
        default: break
        }
        if let step, step > 0 {
            if let steps, steps > 0 { return String(localized: "Step \(step)/\(steps) · \(text)") }
            return String(localized: "Step \(step) · \(text)")
        }
        return text
    }

    /// A question or a block wants the supervisor's (and the user's) eye.
    static func reportWantsAttention(_ kind: String) -> Bool { kind == "question" || kind == "blocked" }
}
