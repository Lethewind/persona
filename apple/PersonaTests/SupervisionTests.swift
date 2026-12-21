import Foundation
import SwiftUI
import Testing
@testable import Persona
import PersonaWire

/// Supervised tasks (#3124, docs/assistant/unified-entry.md ("Supervision")) and their agents' reports (#5112): `supervision` decodes
/// leniently, the chip, the checklist and the lines say what the web says (web/src/lib/supervision.test.ts). Tests run
/// in Chinese (the scheme pins zh-Hans).
struct SupervisionTests {
    private func todo(_ json: String) throws -> TodoItem { try JSON.decoder.decode(TodoItem.self, from: Data(json.utf8)) }

    private func sup(_ s: TaskSupervision = .init(supervisor: "main", doneWhen: ["PR 合并到 master", "截图贴进 PR"]),
                     done: Bool = false, doneBy: String? = nil) -> TodoItem {
        TodoItem(id: "todo_1", title: "部署 hub", doneAt: done ? Date() : nil, doneBy: doneBy, supervision: s)
    }

    // MARK: Decoding

    @Test func decodesAFullSupervision() throws {
        let t = try todo(#"""
        {"id":"todo_1","title":"部署 hub","agents":[],"supervision":{"supervisor":"main","done_when":["PR 合并到 master","截图贴进 PR"],
         "expect_minutes":30,"state":"rework","round":1,"updated_at":"2026-11-05T08:00:00Z",
         "reviews":[{"at":"2026-11-05T08:30:00Z","verdict":"rework","round":1,
                     "checks":[{"criterion":"PR 合并到 master","met":true},{"criterion":"截图贴进 PR","met":false,"evidence":"只有浅色"}],
                     "note":"补深色截图"}],
         "progress":{"kind":"progress","step":3,"steps":5,"text":"在跑迁移","at":"2026-11-05T08:40:00Z"}}}
        """#)
        let s = try #require(t.supervision)
        #expect(s.supervisor == "main" && s.doneWhen.count == 2 && s.expectMinutes == 30 && s.state == "rework" && s.round == 1)
        #expect(s.reviews.count == 1 && s.reviews[0].checks.count == 2 && s.reviews[0].note == "补深色截图" && s.reviews[0].round == 1)
        #expect(s.progress == TaskSupervision.Progress(kind: "progress", step: 3, steps: 5, text: "在跑迁移", at: s.progress?.at))
        #expect(s.updatedAt != nil && s.progress?.at != nil)
    }

    @Test func aTodoWithoutSupervisionHasNone() throws {
        let t = try todo(#"{"id":"todo_2","title":"手动的","agents":[]}"#)
        #expect(t.supervision == nil && t.reviewBadge == nil && t.reviewState == nil)
        let null = try todo(#"{"id":"todo_3","title":"x","agents":[],"supervision":null}"#)
        #expect(null.supervision == nil)
    }

    /// Fields left out take their empty value: only the supervisor, or not even that.
    @Test func aPartialSupervisionDecodes() throws {
        let t = try todo(#"{"id":"todo_1","title":"x","agents":[],"supervision":{"supervisor":"main"}}"#)
        let s = try #require(t.supervision)
        #expect(s.doneWhen.isEmpty && s.reviews.isEmpty && s.state == "" && s.round == 0 && s.expectMinutes == nil && s.progress == nil)
        #expect(t.reviewBadge?.text == "督办中")
        let empty = try todo(#"{"id":"todo_1","title":"x","agents":[],"supervision":{}}"#)
        #expect(empty.supervision?.supervisor == "")
    }

    /// A malformed supervision is as if there were none; the todo itself still decodes.
    @Test func aMalformedSupervisionIsDropped() throws {
        for bad in [#""yes""#, "[1,2]", #"{"done_when":"PR 合并"}"#, #"{"state":5}"#] {
            let t = try todo(#"{"id":"todo_1","title":"部署 hub","agents":[],"supervision":"# + bad + "}")
            #expect(t.title == "部署 hub" && t.supervision == nil, "supervision \(bad)")
        }
    }

    /// A broken progress or reviews list is left out, the rest of the supervision stays.
    @Test func aMalformedProgressOrReviewIsLeftOut() throws {
        let t = try todo(#"""
        {"id":"todo_1","title":"x","agents":[],"supervision":{"supervisor":"main","done_when":["A"],
         "reviews":"none","progress":["not","an","object"],"expect_minutes":"soon","round":"two"}}
        """#)
        let s = try #require(t.supervision)
        #expect(s.doneWhen == ["A"] && s.reviews.isEmpty && s.progress == nil && s.expectMinutes == nil && s.round == 0)
        let partial = try todo(#"{"id":"todo_1","title":"x","agents":[],"supervision":{"progress":{"text":"在跑迁移","step":"3"}}}"#)
        #expect(partial.supervision?.progress == TaskSupervision.Progress(kind: "", text: "在跑迁移"))
    }

    @Test func aSupervisionSurvivesTheCache() throws {
        let t = sup(.init(supervisor: "main", doneWhen: ["A"], state: "pending_review",
                          progress: .init(kind: "question", text: "要不要停写？")))
        let back = try JSON.decoder.decode(TodoItem.self, from: JSON.encoder.encode(t))
        #expect(back.supervision == t.supervision)
    }

    // MARK: Feed

    @Test func feedKindsReviewAndReport() throws {
        let res = try JSON.decoder.decode(APIClient.FeedResponse.self, from: Data(#"""
        {"items":[
          {"id":"f1","conversation":"main","at":"2026-11-05T09:00:00Z","kind":"review","ref":"todo_1",
           "body":{"title":"部署 hub","verdict":"rework","round":2,"note":"补深色截图","checks":[]}},
          {"id":"f2","conversation":"main","at":"2026-11-05T09:01:00Z","kind":"report","ref":"todo_1",
           "body":{"kind":"question","text":"A 先灰度\n还是 B 全量？","evidence":["https://github.com/o/r/pull/902"," ",""],"step":2,"steps":5}},
          {"id":"f3","conversation":"main","at":"2026-11-05T09:02:00Z","kind":"routed","ref":"todo_1","body":{"text":"先修测试","interrupted":true}},
          {"id":"f4","conversation":"main","at":"2026-11-05T09:03:00Z","kind":"routed","ref":"todo_1","body":{"text":"先修测试"}},
          {"id":"f5","conversation":"main","at":"2026-11-05T09:04:00Z","kind":"something_newer","ref":"todo_1"}]}
        """#.utf8))
        #expect(res.items.map(\.kind) == [.review, .report, .routed, .routed, .unknown])
        let review = res.items[0]
        #expect(review.verdict == "rework" && review.round == 2 && review.note == "补深色截图" && review.title == "部署 hub")
        #expect(review.reportKind == nil)
        let report = res.items[1]
        #expect(report.reportKind == "question" && report.text == "A 先灰度\n还是 B 全量？" && report.step == 2 && report.steps == 5)
        #expect(report.evidence == ["https://github.com/o/r/pull/902"])
        #expect(res.items[2].interrupted && !res.items[3].interrupted && !review.interrupted)
    }

    @Test func reportBodyAndEvidenceRemainSeparate() throws {
        let report = try JSON.decoder.decode(FeedItem.self, from: Data(#"""
        {"id":"report","conversation":"main","at":"2026-11-05T09:01:00Z","kind":"report","ref":"todo_1",
         "body":{"kind":"progress","text":"Summary unchanged.\nSee https://example.com/body-link",
                 "evidence":["https://example.com/pull/1","https://example.com/commit/abc","https://example.com/issues/1#comment",
                             "https://example.com/actions/runs/1","/tmp/report-check.xcresult"]}}
        """#.utf8))
        let body = "Summary unchanged.\nSee https://example.com/body-link"
        #expect(report.text == body)
        #expect(ReviewText.reportLine(kind: report.reportKind ?? "", text: report.text ?? "") == body)
        #expect(report.evidence.count == 5)
        #expect(report.evidence.last == "/tmp/report-check.xcresult")
    }

    // MARK: The chip

    @Test func badgeTextsAndTones() {
        func badge(_ state: String, round: Int = 0, done: Bool = false, checks: [TaskSupervision.Check] = []) -> ReviewBadge? {
            sup(.init(supervisor: "main", doneWhen: ["PR 合并到 master", "截图贴进 PR"], state: state, round: round,
                      reviews: checks.isEmpty ? [] : [.init(verdict: "rework", checks: checks)]), done: done).reviewBadge
        }
        #expect(badge("pending_review")?.text == "待验收 · 0/2")
        #expect(badge("pending_review")?.tone == .caution)
        let rework = badge("rework", round: 1, checks: [.init(criterion: "PR 合并到 master", met: true)])
        #expect(rework?.text == "返工第 1 轮 · 1/2" && rework?.tone == .caution)
        #expect(badge("needs_user")?.label == "等你决定" && badge("needs_user")?.tone == .danger)
        #expect(badge("accepted", done: true)?.label == "已验收" && badge("accepted", done: true)?.tone == .positive)
        #expect(badge("cancelled", done: true)?.label == "已取消" && badge("cancelled", done: true)?.tone == .neutral)
        #expect(badge("")?.label == "督办中" && badge("")?.tone == .neutral)
        #expect(badge("a_state_from_later")?.label == "督办中")
        // No criteria: no count.
        #expect(sup(.init(supervisor: "main", state: "needs_user")).reviewBadge?.text == "等你决定")
        #expect(TodoItem(id: "t", title: "x").reviewBadge == nil)
    }

    @Test func personalVerificationIsOpenUntilPass() {
        let ledger = TaskSupervision(supervisor: "main", state: "user_check", reviews: [.init(verdict: "accepted")])
        let waiting = sup(ledger)
        #expect(waiting.doneAt == nil && waiting.reviewState == .userCheck && !waiting.acceptanceStands)
        #expect(waiting.reviewBadge?.label == "待你验收" && waiting.reviewBadge?.tone == .caution)
        let passed = sup(ledger, done: true, doneBy: "review")
        #expect(passed.reviewState == .accepted && passed.reviewBadge?.label == "已验收")
    }

    /// An accepted or cancelled task the user reopened goes on again.
    @Test func reopenedAcceptedCountsAsInProgress() {
        let accepted = TaskSupervision(supervisor: "main", doneWhen: ["A"], state: "accepted")
        #expect(sup(accepted, done: true, doneBy: "review").reviewState == .accepted)
        let reopened = sup(accepted, done: false)
        #expect(reopened.reviewState == .ongoing && reopened.reviewBadge?.label == "督办中")
        let cancelled = TaskSupervision(supervisor: "main", state: "cancelled")
        #expect(sup(cancelled, done: false).reviewState == .ongoing)
    }

    /// A continuation's new round (#11553): `task_plan` continues reopened an accepted task with a new Agent, and the hub
    /// kept the acceptance in the reviews but put the ledger back to going on. The history alone never makes the to-do
    /// accepted; more work sent to the accepted task's Agent (#3156) keeps the ledger, and the chip, accepted.
    @Test func aContinuationShowsItsNewRoundNotTheEarlierAcceptance() {
        let earlier = TaskSupervision.Review(verdict: "accepted", checks: [.init(criterion: "A", met: true)])
        let continued = sup(.init(supervisor: "main", doneWhen: ["A"], state: "", reviews: [earlier]), done: false)
        #expect(!continued.acceptanceStands && continued.reviewState == .ongoing)
        #expect(continued.reviewBadge?.label == "督办中" && continued.reviewBadge?.tone == .neutral)
        let standing = sup(.init(supervisor: "main", doneWhen: ["A"], state: "accepted", reviews: [earlier]), done: false)
        #expect(standing.acceptanceStands && standing.reviewBadge?.label == "已验收")
    }

    @Test func statusLabelOfAReviewedTask() {
        let accepted = sup(.init(supervisor: "main", state: "accepted"), done: true, doneBy: "review")
        #expect(accepted.statusLabel(.done) == "已验收" && accepted.reviewDone)
        let cancelled = sup(.init(supervisor: "main", state: "cancelled"), done: true, doneBy: "review")
        #expect(cancelled.statusLabel(.done) == "已取消")
        let auto = TodoItem(id: "t", title: "x", doneAt: Date(), doneBy: "auto", doneReason: "PR 已合并")
        #expect(auto.statusLabel(.done) == "自动完成" && auto.closedReason == "PR 已合并")
        let byHand = TodoItem(id: "t", title: "x", doneAt: Date(), doneBy: nil, doneReason: "x")
        #expect(byHand.statusLabel(.done) == "已完成" && byHand.closedReason == nil)
        var reviewed = cancelled
        reviewed.doneReason = "  不需要了 "
        #expect(reviewed.closedReason == "不需要了")
        // Open: the state's own label, the chip says the rest.
        #expect(sup(.init(supervisor: "main", state: "rework")).statusLabel(.working) == "工作中")
    }

    // MARK: The checklist

    /// Each criterion takes the verdict of the latest review that judged it; criteria judged but not given follow.
    @Test func checklistUsesTheLatestReviewPerCriterion() {
        let s = TaskSupervision(supervisor: "main", doneWhen: ["PR 合并到 master", "截图贴进 PR", "部署"], reviews: [
            .init(verdict: "rework", checks: [.init(criterion: "PR 合并到 master", met: false, evidence: "还没合"),
                                               .init(criterion: "截图贴进 PR", met: false, evidence: "没截图"),
                                               .init(criterion: "顺手改了文档", met: true)]),
            .init(verdict: "rework", round: 2, checks: [.init(criterion: "PR 合并到 master", met: true, evidence: " "),
                                                         .init(criterion: "顺手改了文档", met: false, evidence: "又删了")]),
        ])
        #expect(s.checklist == [
            ReviewCheckItem(criterion: "PR 合并到 master", mark: .met, evidence: nil),
            ReviewCheckItem(criterion: "截图贴进 PR", mark: .missing, evidence: "没截图"),
            ReviewCheckItem(criterion: "部署", mark: .open, evidence: nil),
            ReviewCheckItem(criterion: "顺手改了文档", mark: .missing, evidence: "又删了"),
        ])
        #expect(s.checkCount == "1/4")
        #expect(TaskSupervision(supervisor: "main").checklist.isEmpty && TaskSupervision(supervisor: "main").checkCount == "")
        #expect(s.latestReview?.round == 2)
    }

    // MARK: Lines

    @Test func progressAndReportLines() {
        func line(_ p: TaskSupervision.Progress?) -> String? { TaskSupervision(supervisor: "main", progress: p).progressLine }
        #expect(line(nil) == nil)
        #expect(line(.init(kind: "progress", text: "")) == nil)
        #expect(line(.init(kind: "progress", step: 3, steps: 5, text: "在跑迁移")) == "第 3/5 步 · 在跑迁移")
        #expect(line(.init(kind: "progress", step: 2, text: "在跑迁移")) == "第 2 步 · 在跑迁移")
        #expect(line(.init(kind: "progress", step: 0, steps: 5, text: "在跑迁移")) == "在跑迁移")
        #expect(line(.init(kind: "progress", text: "在跑迁移")) == "在跑迁移")
        #expect(line(.init(kind: "question", step: 2, steps: 5, text: "要不要停写？")) == "问 Persona：要不要停写？")
        #expect(ReviewText.reportLine(kind: "blocked", text: "等 CI") == "卡住了：等 CI")
        #expect(ReviewText.reportLine(kind: "done", text: "PR 已合并") == "说做完了：PR 已合并")
        #expect(ReviewText.reportWantsAttention("question") && ReviewText.reportWantsAttention("blocked") && !ReviewText.reportWantsAttention("done"))
    }

    @Test func reviewVerdictLabels() {
        #expect(ReviewText.verdict("accepted", round: nil) == "已验收")
        #expect(ReviewText.verdict("rework", round: 2) == "返工第 2 轮")
        #expect(ReviewText.verdict("rework", round: nil) == "返工第 1 轮")
        #expect(ReviewText.verdict("needs_user", round: nil) == "等你决定")
        #expect(ReviewText.verdict("cancelled", round: nil) == "已取消")
        #expect(ReviewText.verdict("", round: nil) == "验收")
    }

    // MARK: Cross-Model Review (#1808, #2173, RFC #24087)

    @Test func autoReviewFieldsDecodeRoundTripAndPreserveClosedSupervisionState() throws {
        let t = try todo(#"""
        {"id":"todo_ar","title":"独立评审任务","agents":[],"supervision":{
          "supervisor":"main","done_when":["测试全绿"],"state":"pending_review","round":1,"reviews":[],
          "auto_review_running":false,
          "auto_review":{
            "id":"rv_a1b2c3","state":"blocking","count":3,"blocking":1,
            "findings":"## Findings\n- Missing nil check","started_at":"2026-12-06T12:00:00Z",
            "deadline_at":"2026-12-06T12:15:00Z","ended_at":"2026-12-06T12:03:00Z",
            "launcher":"codex","model":"gpt-5","effort":"high","outcome":"rework_cap_reached",
            "rework_round":2,"turns":5,"tool_calls":11,"dedup_joined":true,"error":"rework cap reached"
          }
        }}
        """#)
        let s = try #require(t.supervision)
        #expect(s.state == "pending_review" && t.reviewState == .pendingReview)
        #expect(s.autoReviewRunning == false)
        let ar = try #require(s.autoReview)
        #expect(ar.id == "rv_a1b2c3" && ar.state == "blocking" && ar.count == 3 && ar.blocking == 1)
        #expect(ar.launcher == "codex" && ar.model == "gpt-5" && ar.effort == "high")
        #expect(ar.outcome == .reworkCapReached && ar.reworkRound == 2 && ar.turns == 5 && ar.toolCalls == 11)
        #expect(ar.dedupJoined == true && ar.error == "rework cap reached")
        let back = try JSON.decoder.decode(TodoItem.self, from: JSON.encoder.encode(t))
        #expect(back.supervision?.autoReview == ar)

        // Malformed auto_review or unknown future outcome never drops supervision.
        let future = try todo(#"{"id":"todo_ar2","title":"x","agents":[],"supervision":{"supervisor":"main","state":"","auto_review":{"id":"rv_f","state":"failed","outcome":"future_reason"},"auto_review_running":true}}"#)
        #expect(future.supervision?.autoReview?.outcome == .unknown("future_reason"))
        #expect(future.supervision?.autoReviewRunning == true)
        let malformed = try todo(#"{"id":"todo_ar3","title":"x","agents":[],"supervision":{"supervisor":"main","state":"","auto_review":"not_an_object"}}"#)
        #expect(malformed.supervision != nil && malformed.supervision?.autoReview == nil)
    }

    @Test func decodesAcceptanceRecheckAndUpdatesReviewBadge() throws {
        let t = try todo(#"""
        {"id":"todo_rc","title":"验收任务","agents":[],"supervision":{
          "supervisor":"main","state":"user_check","round":1,"reviews":[],
          "acceptance_recheck":{"reason":"links","requested_at":"2026-12-13T08:00:00Z","queued":true}
        }}
        """#)
        let recheck = try #require(t.supervision?.acceptanceRecheck)
        #expect(recheck.reason == "links" && recheck.queued == true && recheck.requestedAt != nil)
        #expect(t.reviewBadge?.label == TaskSupervision.AcceptanceRecheck.waitingBadge)
        #expect(t.reviewBadge?.tone == .caution)
        let retrying = try todo(#"{"id":"todo_rc2","title":"x","agents":[],"supervision":{"supervisor":"main","state":"user_check","acceptance_recheck":{"reason":"delivery","queued":false}}}"#)
        #expect(retrying.supervision?.acceptanceRecheck?.reason == "delivery")
        #expect(retrying.supervision?.acceptanceRecheck?.queued == false)
        let malformed = try todo(#"{"id":"todo_rc3","title":"x","agents":[],"supervision":{"supervisor":"main","state":"user_check","acceptance_recheck":"bad"}}"#)
        #expect(malformed.supervision != nil && malformed.supervision?.acceptanceRecheck == nil)
    }

    @Test func planTaskEffortAndTodoAskHeadlineDetailRoundTripForSecondOpinionHash() throws {
        let taskJSON = #"{"title":"Deploy <v2> & verify /api/v1","prompt":"Run rollout\nwith checks","machine":"m1","cwd":"/repo/app","launcher":"claude","model":"opus","effort":"high","permission":"default","readonly":false}"#
        let task = try JSON.decoder.decode(PlanTask.self, from: Data(taskJSON.utf8))
        #expect(task.effort == "high")
        let encoded = try JSON.encoder.encode(task)
        let decoded = try JSON.decoder.decode(PlanTask.self, from: encoded)
        #expect(decoded.effort == "high")
        #expect(SecondOpinionHash.planContentHash(planID: "plan-1", tasks: [decoded.secondOpinionDraftTask])
            == "sha256:c9b6519563c9c6b91e33b5f17034809aa53f7e93568a686e9fdd83ead39d6fd0")

        let askJSON = #"""
        {"outcome":"decide","asked_at":"2026-12-06T20:00:00.987654321+08:00","question":"Approve swap?",
         "headline":"DB driver swap","detail":"Moves pool to pgx/v5","recommend":"Approve <now>",
         "why_owner":"irreversible","cost_of_waiting":"Blocks release",
         "options":[{"label":"Approve <now>","leads_to":"Swap & deploy /prod"},{"label":"Hold","leads_to":"Wait"}]}
        """#
        let ask = try JSON.decoder.decode(TodoAsk.self, from: Data(askJSON.utf8))
        #expect(ask.headline == "DB driver swap" && ask.detail == "Moves pool to pgx/v5")
        let askBack = try JSON.decoder.decode(TodoAsk.self, from: JSON.encoder.encode(ask))
        #expect(askBack.headline == "DB driver swap" && askBack.detail == "Moves pool to pgx/v5")
        let decHash = SecondOpinionHash.decisionContentHash(askBack.secondOpinionHashInput(todoID: "todo-1", title: "Switch <DB> & migrate /prod"))
        #expect(decHash == "sha256:bc43e9e3196ee30ba99ac79c474e27584c04dae6d286b52ef59427b189acbb1f")
    }

    @Test func interactionDecodesAndEncodesEightCrossModelReviewFields() throws {
        let json = #"""
        {"id":"ix_rev_1","machine_id":"m1","session_id":"s1","kind":"question","tool_name":"persona_session_review",
         "summary":"2 findings · codex (gpt-5)",
         "review_report":"### Findings\n1. Check lock ordering",
         "review_count":2,"blocking_count":1,"reviewer_session_id":"rev_s9",
         "reviewer_launcher":"codex","reviewer_model":"gpt-5",
         "review_kind":"plan","review_content_hash":"sha256:deadbeef",
         "questions":[{"question":"Send review findings to agent?","header":"Review","multi_select":false,
                       "options":[{"label":"Send to agent"},{"label":"Dismiss","action":"defer"}]}]}
        """#
        let ix = try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
        #expect(ix.isSessionReview)
        #expect(ix.reviewReport == "### Findings\n1. Check lock ordering")
        #expect(ix.reviewCount == 2 && ix.reviewBlockingCount == 1)
        #expect(ix.reviewerSessionID == "rev_s9" && ix.reviewerLauncher == "codex" && ix.reviewerModel == "gpt-5")
        #expect(ix.reviewKind == .plan && ix.reviewContentHash == "sha256:deadbeef")

        let roundTrip = try JSON.decoder.decode(Interaction.self, from: JSON.encoder.encode(ix))
        #expect(roundTrip.isSessionReview)
        #expect(roundTrip.reviewReport == ix.reviewReport)
        #expect(roundTrip.reviewCount == 2 && roundTrip.reviewBlockingCount == 1)
        #expect(roundTrip.reviewerSessionID == "rev_s9" && roundTrip.reviewerLauncher == "codex" && roundTrip.reviewerModel == "gpt-5")
        #expect(roundTrip.reviewKind == .plan && roundTrip.reviewContentHash == "sha256:deadbeef")

        // Unknown future review_kind never drops the interaction.
        let unknownKindJSON = #"{"id":"ix_rev_2","machine_id":"m1","session_id":"s1","kind":"question","tool_name":"persona_session_review","review_kind":"design_doc"}"#
        let unknownIx = try JSON.decoder.decode(Interaction.self, from: Data(unknownKindJSON.utf8))
        #expect(unknownIx.reviewKind == .unknown("design_doc"))
    }
}

/// Synthetic transcript contract for #2092, matching web/src/lib/turns.supervision.test.ts. No real chat or UI needed.
struct ChatSupervisionTests {
    // i18n-ignore: the exact header, marker and level tag are protocol data, not user-facing copy.
    private static let raw = "📋 督办：你派出去的任务有 2 个要你处理\n<persona-supervision level=\"triage\" />\n这是 Persona 的督办消息\nCheck the fictional release task."

    private func input(_ seq: Int, text: String? = nil, queued: Bool = false) -> Item {
        Item(id: "u\(seq)#0", seq: seq, role: "user", kind: .text, text: text ?? Self.raw, queued: queued)
    }

    private func call(_ seq: Int, _ name: String, input: JSONValue? = nil) -> Item {
        Item(id: "t\(seq)#0", seq: seq, role: "assistant", kind: .toolUse, toolUseID: "call\(seq)", toolName: name, toolInput: input)
    }

    private func result(_ seq: Int, _ use: Item, text: String = "ok", error: Bool = false) -> Item {
        Item(id: "r\(seq)#0", seq: seq, role: "user", kind: .toolResult, text: text, toolUseID: use.toolUseID, isError: error)
    }

    private func visible(_ items: [Item], live: Bool = false) -> Bool {
        let results = Dictionary(uniqueKeysWithValues: items.filter { $0.kind == .toolResult && $0.toolUseID != nil }.map { ($0.toolUseID!, $0) })
        return Supervision.visible(items, results: results, live: live)
    }

    private func turns(_ items: [Item]) -> [Turn] {
        ChatBlock.build(ChatStore.buildRows(items)).compactMap { if case .turn(let t) = $0 { t } else { nil } }
    }

    @Test func recognizesLegacyTextAndExactLevelsWithoutChangingRawInput() throws {
        let original = "<persona-context kind=\"context\">Fictional snapshot</persona-context>\n" + Self.raw
        let parsed = try #require(Injected.of(input(1, text: original)))
        #expect(parsed.kind == "system" && parsed.isSupervision && parsed.level == "triage")
        #expect(input(1, text: original).text == original)
        #expect(Injected.parse(Self.raw.replacingOccurrences(of: "level=\"triage\"", with: "level=\"user\""))?.level == "user")
        #expect(Injected.parse(Self.raw.replacingOccurrences(of: "<persona-supervision level=\"triage\" />\n", with: ""))?.level == "triage")
        #expect(Injected.parse(Self.raw.replacingOccurrences(of: "level=\"triage\"", with: "level=\"other\""))?.level == "triage")
        #expect(Injected.parse(String(Self.raw.split(separator: "\n")[0])) == nil)
        #expect(Injected.parse("A real request\n<persona-supervision level=\"user\" />") == nil)
        #expect(Injected.parse("A real request\n" + Self.raw) == nil)
    }

    @Test func decodesLevelsAndDefaultsLegacyMarksThroughOf() throws {
        let legacy = try JSON.decoder.decode(Item.self, from: Data(#"{"id":"u1#0","seq":1,"role":"user","kind":"text","injected":{"kind":"system","state":"supervise","line":"Check tasks"}}"#.utf8))
        #expect(legacy.injected?.level == nil)
        #expect(Injected.of(legacy)?.level == "triage")
        #expect(!visible([legacy]))
        var marked = legacy
        marked.text = Self.raw.replacingOccurrences(of: "level=\"triage\"", with: "level=\"user\"")
        #expect(Injected.of(marked)?.level == "user")
        marked.injected?.level = "triage" // An explicit hub level wins over text.
        #expect(Injected.of(marked)?.level == "triage")
        marked.injected?.level = "user"
        let decoded = try JSON.decoder.decode(Item.self, from: JSON.encoder.encode(marked))
        #expect(decoded.injected?.level == "user" && visible([decoded]))
    }

    @Test func realUsersAndPeersAreNeverRecognizedFromTheirWords() {
        var user = input(1)
        user.clientMsgID = "fictional-message"
        #expect(Injected.of(user) == nil)
        user.clientMsgID = nil
        user.from = "fictional-peer"
        #expect(Injected.of(user) == nil)
        user.from = nil
        user.role = "assistant"
        #expect(Injected.of(user) == nil)
        #expect(!PendingMessage.arrived(PendingMessage(text: Self.raw, images: [], createdAt: nil), as: input(1)))
    }

    @Test func canonicalToolNamespacesMatchTheWebExactly() {
        for bare in ["notify_user", "ask_user", "supervision_finish", "task_review", "ask_escalate"] {
            for prefix in ["", "mcp__persona__", "mcp__plugin_persona__", "mcp__\(LegacyNames.product)__", "mcp__plugin_\(LegacyNames.product)__",
                           "mcp_persona_", "mcp_persona_0c671287_", "mcp_\(LegacyNames.product)_", "mcp_\(LegacyNames.product)_55a1c59d_"] {
                #expect(Supervision.tool(prefix + bare) == bare)
            }
            for prefix in ["mcp__fictional__", "mcp__persona_other__", "mcp__plugin_persona_other__", "mcp__persona__extra__", "mcp_persona_other_"] {
                #expect(Supervision.tool(prefix + bare) == nil)
            }
        }
        for name in [nil, "", "mcp__persona", "mcp__persona__", "notify_user_extra", "AskUserQuestion", "task_done"] {
            #expect(Supervision.tool(name) == nil)
        }
    }

    @Test func notificationsAndQuestionsNeedSuccessfulResults() {
        for name in ["notify_user", "ask_user", "mcp__persona__notify_user", "mcp__plugin_persona__ask_user"] {
            let use = call(2, name)
            #expect(visible([input(1), use, result(3, use)]))
            #expect(!visible([input(1), use, result(3, use, text: #"{"visibility":"user"}"#, error: true)], live: true))
        }
        let unrelated = call(2, "mcp__fictional__notify_user")
        #expect(!visible([input(1), unrelated, result(3, unrelated)]))
    }

    @Test(arguments: ["persona_tool_call", "mcp_persona_0c671287_persona_call", "mcp__plugin_persona__persona_call", "persona.persona_call"])
    func foldedCallsUseTheInnerToolAndItsArguments(wrapper: String) {
        func folded(_ name: String, _ arguments: [String: JSONValue]) -> Item {
            call(2, wrapper, input: .object(["name": .string(name), "arguments": .object(arguments)]))
        }
        #expect(visible([input(1), folded("ask_user", [:])], live: true))
        let review = folded("task_review", ["verdict": .string("accepted")])
        #expect(visible([input(1), review, result(3, review)]))
        let finish = folded("supervision_finish", ["visibility": .string("silent")])
        let receipt = result(3, finish, text: #"{"visibility":"silent"}"#)
        #expect(Supervision.completedSilent([input(1), finish, receipt], results: ["call2": receipt], live: false))
    }

    @Test func malformedAndThirdPartyDispatchesDoNotPromote() {
        let names = ["mcp__fictional__persona_tool_call", "mcp__persona__persona_tool_call"]
        let valid = JSONValue.object(["name": .string("ask_user"), "arguments": .object([:])])
        #expect(!visible([input(1), call(2, names[0], input: valid)], live: true))
        for malformed: JSONValue in [
            .array([valid]), .object(["name": .bool(true)]), .object(["name": .string(" ")]),
            .object(["name": .string("ask_user"), "arguments": .string("{}")]),
            .object(["name": .string("ask_user"), "arguments": .array([])]),
            .object(["name": .string("ask_user"), "verdict": .string("accepted")]),
            .object(["name": .string("mcp__fictional__ask_user"), "arguments": .object([:])]),
            .object(["name": .string("persona_call"), "arguments": valid]),
        ] {
            #expect(!visible([input(1), call(2, names[1], input: malformed)], live: true))
        }
    }

    @Test func foldedRemindersOpenAsTheRealToolWithTheirArguments() {
        let inner = JSONValue.object(["prompt": .string("Check the release.")])
        let use = call(2, "mcp__persona__persona_tool_call",
                       input: .object(["name": .string("schedule_followup"), "arguments": inner]))
        let wrapped = ToolCall(use: use, result: nil)
        #expect(ToolNaming.tableName(wrapped.name) == "schedule_followup")
        #expect(wrapped.input == inner)
        #expect(wrapped.use == use)

        for input: JSONValue in [.object(["name": .string("ask_user")]),
                                 .object(["name": .string("ask_user"), "arguments": .null])] {
            #expect(visible([self.input(1), call(2, "persona_tool_call", input: input)], live: true))
        }
    }

    @Test func escalationPromotesOnlyWhenItReachesTheOwner() {
        let direct = call(2, "mcp__persona__ask_escalate")
        let wrapped = call(2, "persona_tool_call", input: .object([
            "name": .string("ask_escalate"), "arguments": .object([:]),
        ]))
        for use in [direct, wrapped] {
            #expect(visible([input(1), use], live: true))
            #expect(visible([input(1), use, result(3, use, text: #"{"background":false}"#)]))
            #expect(!visible([input(1), use, result(3, use, text: #"{"background":true}"#)]))
            #expect(!visible([input(1), use, result(3, use, error: true)], live: true))
        }
    }

    @Test func onlyLivePendingQuestionsPromoteBeforeTheirResult() {
        for name in ["ask_user", "mcp__persona__ask_user"] {
            #expect(visible([input(1), call(2, name)], live: true))
            #expect(!visible([input(1), call(2, name)]))
        }
        for name in ["notify_user", "supervision_finish", "task_review", "mcp__fictional__ask_user"] {
            #expect(!visible([input(1), call(2, name, input: .object(["visibility": .string("user"), "verdict": .string("accepted")]))], live: true))
        }
    }

    @Test func finishUsesTheSuccessfulReceiptNotRequestedVisibility() {
        let use = call(2, "mcp__persona__supervision_finish", input: .object(["visibility": .string("user")]))
        for text in [#"{"visibility":"silent"}"#, "not JSON", "null", #"{"level":"user"}"#, #"[{"visibility":"user"}]"#, #"{"visibility":true}"#] {
            #expect(!visible([input(1), use, result(3, use, text: text)]), "receipt: \(text)")
        }
        #expect(visible([input(1), use, result(3, use, text: #"{"visibility":"user"}"#)]))
        #expect(!visible([input(1), use, result(3, use, text: #"{"visibility":"user"}"#, error: true)]))
    }

    @Test func antigravityTimestampWrappedFinishReceiptsFoldFallbackRepliesWithoutAlteringPlainText() {
        let headers = "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n" +
            "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n"
        let silentReceipt = #"{"level":"triage","summary":"All quiet.","visibility":"silent"}"#
        #expect(HubNaming.stripToolResultTimestampHeaders(headers + silentReceipt) == silentReceipt)
        #expect(HubNaming.stripToolResultTimestampHeaders("Created At: 2026-11-23T09:10:40Z\r\nCompleted At: 2026-11-23T09:10:44Z\r\nOutput:\r\n" + silentReceipt) == silentReceipt)
        let plain = "Created At: 2026-11-23\nCompleted At: 2026-11-23\nHello"
        #expect(HubNaming.stripToolResultTimestampHeaders(plain) == plain)
        let single = "Created At: 2026-11-23T16:10:40+08:00\nTitle: Notes"
        #expect(HubNaming.stripToolResultTimestampHeaders(single) == single)

        let finish = call(2, "mcp_persona_supervision_finish")
        let fallback = Item(id: "a4#0", seq: 4, role: "assistant", kind: .text, text: "OK")
        #expect(!visible([input(1), finish, result(3, finish, text: headers + silentReceipt), fallback]))
        #expect(visible([input(1), finish, result(3, finish, text: headers + #"{"visibility":"user"}"#), fallback]))
        #expect(visible([input(1), finish, result(3, finish, text: "Created At: yesterday\n" + silentReceipt), fallback]))
    }

    @Test func reviewsPromoteOnlyAcceptedOrNeedsUserWithSuccessfulResults() {
        for verdict in ["accepted", "needs_user", "rework", "cancelled", "pending_review"] {
            let use = call(2, "task_review", input: .object(["verdict": .string(verdict)]))
            #expect(visible([input(1), use, result(3, use)]) == (verdict == "accepted" || verdict == "needs_user"))
            #expect(!visible([input(1), use, result(3, use, error: true)]))
        }
    }

    @Test func promotionCannotBeHiddenByALaterSilentFinish() {
        let notify = call(2, "notify_user"), finish = call(4, "supervision_finish")
        #expect(visible([input(1), notify, result(3, notify), finish, result(5, finish, text: #"{"visibility":"silent"}"#)]))
        var retained = call(2, "Read")
        retained.supervisionUser = true
        #expect(visible([input(1), retained, finish, result(5, finish, text: #"{"visibility":"silent"}"#)]))
    }

    @Test func resultIndexAssociatesLateReceiptsWithTheirOriginalRound() {
        let use = call(2, "notify_user"), late = result(5, use)
        #expect(Supervision.visible([input(1), use], results: [use.toolUseID!: late], live: false))
        #expect(!Supervision.visible([input(4, text: "Next real request"), late], results: [use.toolUseID!: late], live: false))
    }

    /// The item's own mark is under the hub's item key too (`proto.Item.SupervisionUser`, restored by #7160), so a page,
    /// a cache restore and the core's replay all read the same field.
    @Test func foldAndClientPromotionRoundTripUnderTheHubsKey() throws {
        let json = #"{"id":"fold:t2#0","seq":2,"role":"assistant","kind":"fold","fold":{"items":4,"tools":2,"thoughts":0,"through_seq":5,"through_id":"r5#0","supervision_user":true}}"#
        var folded = try JSON.decoder.decode(Item.self, from: Data(json.utf8))
        #expect(folded.fold?.supervisionUser == true && visible([input(1), folded]))
        folded.supervisionUser = true
        let data = try JSON.encoder.encode(folded)
        let value = try JSONDecoder().decode(JSONValue.self, from: data)
        #expect(value["supervision_user"] == .bool(true))
        #expect(value["supervisionUser"] == nil)
        #expect(value["fold"]?["supervision_user"] == .bool(true))
        #expect(try JSON.decoder.decode(Item.self, from: data) == folded)
        folded.fold?.supervisionUser = nil
        folded.supervisionUser = nil
        #expect(!visible([input(1), folded]))
        #expect(ChatCache.folder == "chats-v28")
    }

    @Test func queuedSupervisionAndTheNextGenuineQueuedInputAreSeparateTurns() {
        let items = [input(1, text: "First real request"), call(2, "Read"), input(3, queued: true), call(4, "Read"),
                     input(5, text: "Next real request", queued: true), call(6, "Read"), input(7, text: "One more detail", queued: true)]
        let built = turns(items)
        #expect(built.map(\.id) == ["u1#0", "u3#0", "u5#0"])
        #expect(built.map { $0.users.map(\.id) } == [["u1#0"], ["u3#0"], ["u5#0", "u7#0"]])
        #expect(built[1].ordered.allSatisfy { $0.id != "u5#0" })
    }

    @Test func sameEntryTextAndImagesStayInTheSupervisionRound() {
        let photo = Item(id: "u3#0", seq: 3, role: "user", kind: .image, image: ImagePayload(mime: "image/png", data: ""))
        var supervise = input(3, queued: true)
        supervise.id = "u3#1"
        var extra = input(3, text: "Extra fictional detail")
        extra.id = "u3#2"
        let items = [input(1, text: "First real request"), call(2, "Read"), photo, supervise, extra, call(4, "Read"),
                     input(5, text: "Next real request", queued: true)]
        let built = turns(items)
        #expect(built.map { $0.users.map(\.id) } == [["u1#0"], ["u3#1", "u3#0", "u3#2"], ["u5#0"]])
        #expect(built[1].users.compactMap(\.userInput).map(\.text).contains(Self.raw))
        #expect(!built[1].process.contains { $0.isUserInput })
    }

    @Test func imageOnlyQueuedInputAfterSupervisionOpensANewTurn() {
        let first = Item(id: "u4#0", seq: 4, role: "user", kind: .image, image: ImagePayload(mime: "image/png", data: ""), queued: true)
        var second = first
        second.id = "u4#1"
        let built = turns([input(1), call(2, "Read"), first, second, call(5, "Read")])
        #expect(built.map { $0.users.map(\.id) } == [["u1#0"], ["u4#0", "u4#1"]])
        #expect(built[1].process.allSatisfy { !$0.isUserInput })
    }

    @Test func recapContinuationsDoNotAbsorbTheNextGenuineQueuedInput() {
        let recap = Item(id: "recap#0", seq: 3, role: "system", kind: .recap, text: "Fictional recap")
        let built = turns([input(1), call(2, "Read"), recap, call(4, "Read"), input(5, text: "Next real request", queued: true)])
        #expect(built.map { $0.users.map(\.id) } == [["u1#0"], [], ["u5#0"]])
        #expect(built[1].ordered.map(\.id) == ["tools-t4#0"])
    }
}
