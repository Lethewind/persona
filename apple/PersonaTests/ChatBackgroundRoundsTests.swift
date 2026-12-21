import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Background rounds in the main conversation (docs/apple/ios.md "Background rounds"): rounds another conversation, a
/// follow-up or a scheduled task started fold into one line, keep the supervision rule for what stays shown, never show
/// a scheduled prompt, and group Needs You by supervising conversation. Off, everything is as before.
@MainActor struct ChatBackgroundRoundsTests {
    private func item(_ seq: Int, role: String = "assistant", kind: ItemKind = .text, text: String = "Synthetic answer") -> Item {
        Item(id: "synthetic-\(seq)#0", seq: seq, role: role, kind: kind, text: text)
    }

    private func narration(_ seq: Int) -> Item {
        var value = item(seq, text: "Checking synthetic evidence")
        value.narration = true
        return value
    }

    /// A supervising conversation's message, marked with its source.
    private func relayed(_ seq: Int = 1) -> Item {
        var value = item(seq, role: "user", text: "Synthetic supervisor message")
        value.source = .object(["kind": .string("conversation"), "conversation_id": .string("leader-a"), "title": .string("Release review")])
        return value
    }

    /// A scheduled run (`daily`, so `patrol`) or a follow-up (`once`), marked by the hub.
    private func scheduled(_ seq: Int = 1, state: String) -> Item {
        var value = item(seq, role: "user", text: "Synthetic scheduled prompt for the model")
        value.injected = Injected(kind: "followup", state: state, title: "Morning brief", line: "Synthetic one-line notice",
                                  detail: "Synthetic prompt the user wrote")
        return value
    }

    private func build(_ items: [Item], background: Bool = true, main: Bool = true, relayPreference: Bool? = nil, latestNeedsAttention: Bool = false, open: Set<String> = [], active: Bool = false, pending: BackgroundFoldPending? = nil) -> [ChatLine] {
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let live = active ? blocks.last.flatMap { if case .turn(let t) = $0 { t.id } else { nil } } : nil
        return ChatLines(openWork: [], foldSupervision: true, foldBackground: background, main: main, foldRoutineRelayReplies: main && relayPreference == true, latestReplyNeedsAttention: latestNeedsAttention, openSupervision: open, active: active, activePending: pending)
            .build(blocks, live: live)
    }

    private func toolUse(_ seq: Int, _ name: String, id: String, input: JSONValue? = nil) -> Item {
        var value = item(seq, kind: .toolUse, text: "")
        value.toolName = name
        value.toolUseID = id
        value.toolInput = input
        return value
    }

    private func toolResult(_ seq: Int, of use: Item, text: String, error: Bool = false) -> Item {
        var value = item(seq, role: "user", kind: .toolResult, text: text)
        value.toolUseID = use.toolUseID
        value.isError = error
        return value
    }

    private func supervised(_ seq: Int, text: String = "Synthetic supervision round") -> Item {
        var value = item(seq, role: "user", text: text)
        value.source = .object(["kind": .string("supervision")])
        return value
    }

    private func folded(_ lines: [ChatLine]) -> (line: ChatLine, source: MessageSource?)? {
        for line in lines {
            switch line.content {
            case .supervision(_, _, _, let source):
                return (line, source)
            case .backgroundGroup(_, let members, _, _):
                for member in members {
                    if case .round(let round) = member, case .supervision(_, _, _, let source) = round.content {
                        return (line, source)
                    }
                }
            default:
                continue
            }
        }
        return nil
    }

    private func roundMember(_ line: ChatLine) -> ChatLine? {
        switch line.content {
        case .supervision:
            return line
        case .backgroundGroup(_, let members, _, _):
            for member in members {
                if case .round(let round) = member { return round }
            }
            return nil
        default:
            return nil
        }
    }

    private func askUser(_ seq: Int) -> [Item] {
        var call = item(seq, kind: .toolUse)
        call.toolName = "mcp__persona__ask_user"
        call.toolUseID = "synthetic-ask"
        var result = item(seq + 1, role: "user", kind: .toolResult, text: "Synthetic choice")
        result.toolUseID = call.toolUseID
        return [call, result]
    }

    // MARK: Folding

    @Test func supervisorRoundFoldsAndOpensToItsMessage() throws {
        let items = [relayed(), narration(2)]
        let lines = build(items)
        #expect(lines.count == 1)
        let fold = try #require(folded(lines))
        #expect(fold.source?.kind == "conversation")
        #expect(fold.source?.displayLabel == "Release review")
        let opened = build(items, open: [fold.line.id])
        // The message shows as its source block with its text, not as raw supervision input.
        #expect(!opened.contains { if case .supervisionInput = $0.content { true } else { false } })
        let input = try #require(opened.first { if case .row(.user(let i)) = $0.content { i.id == items[0].id } else { false } })
        #expect(!input.hidesPrompt)
        #expect(opened.contains { if case .row(.assistant(let i)) = $0.content { i.id == items[1].id } else { false } })
    }

    @Test func ownerMarkedInputsStayOpenEvenWithSilentReceipts() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "mcp__persona__supervision_finish"
        finish.toolUseID = "finish"
        var receipt = item(3, role: "user", kind: .toolResult, text: #"{"visibility":"silent"}"#)
        receipt.toolUseID = "finish"
        for flag in ["owner_subscribed", "owner_quoted"] {
            for kind in ["notice", "conversation", "patrol", "supervision"] {
                var input = item(1, role: "user")
                input.source = .object(["kind": .string(kind), "title": .string("Persona"), flag: .bool(true)])
                let answer = item(4, text: "This answer stays in the main conversation.")
                #expect(MessageSource.of(input)?.ownerVisible == true)
                let lines = build([input, finish, receipt, answer], relayPreference: true)
                #expect(folded(lines) == nil)
                #expect(lines.contains { $0.id == answer.id })
            }
        }
    }

    @Test func collapsedSummaryReadsStructuredOutcomeBeforeReplyAndDropsContext() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "supervision_finish"
        finish.toolUseID = "finish"
        finish.toolInput = .object(["summary": .string("Previous summary")])
        var result = item(3, role: "user", kind: .toolResult, text: #"{"summary":"**Merged** [review](https://example.com)."}"#)
        result.toolUseID = "finish"
        let answer = item(4, text: "<persona-context kind=\"context\">Private notes</persona-context> **Merged** [review](https://example.com).")
        #expect(ChatLines.backgroundSummary([relayed(), finish, result, answer], results: ["finish": result], source: nil) == "Merged review.")
        #expect(ChatLines.backgroundSummary([relayed(), answer], results: [:], source: nil) == "Merged review.")
    }

    @Test func collapsedSummaryUsesFoldedFinishArguments() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "persona_call"
        finish.toolUseID = "finish"
        finish.toolInput = .object([
            "name": .string("supervision_finish"),
            "arguments": .object(["summary": .string("The checks passed.")]),
        ])
        #expect(ChatLines.backgroundSummary([relayed(), finish], results: [:], source: nil) == "The checks passed.")
    }

    @Test func inboxFallbackKeepsItsSourceAndCoalescesOnlyTheMatchingReceipt() {
        var notice = item(1, role: "user", text: """
            Inbox auto-forward fallback for task "Release review" (release-task)
            Canonical URL: https://example.com/review/1
            Fallback reason: Agent unavailable

            <persona-untrusted-inbox-event>
            source: example
            inbox_item_id: release-event
            ---
            The release checks have finished.
            </persona-untrusted-inbox-event>
            """)
        notice.source = .object(["kind": .string("notice"), "title": .string("Task Release review")])
        func receipt(_ id: String, task: String, event: String) -> FeedItem {
            FeedItem(id: id, conversation: "main", at: Date(timeIntervalSince1970: 1), kind: .routed, ref: task, body: .object([
                "from": .string("assistant"), "todo_forward_status": .string("fallback"), "inbox_item": .string(event),
                "canonical_url": .string("https://example.com/review/1"),
            ]))
        }
        let matching = receipt("matching", task: "release-task", event: "release-event")
        let otherTask = receipt("other-task", task: "another-task", event: "release-event")
        let otherEvent = receipt("other-event", task: "release-task", event: "another-event")
        let feed = [matching, otherTask, otherEvent]
        let chat = build([notice])
        let lines = ChatLines.mergeFeed(chat, feed, compactBackgroundSources: true)

        #expect(lines.contains { $0.holds(notice.id) })
        #expect(!lines.contains { $0.id == "feed-matching" })
        #expect(lines.contains { $0.id == "feed-other-task" })
        #expect(lines.contains { $0.id == "feed-other-event" })
        #expect(ChatLines.mergeFeed([], [matching], compactBackgroundSources: true).map(\.id) == ["feed-matching"])
        #expect(ChatLines.mergeFeed(chat, feed).contains { $0.id == "feed-matching" })

        var compacted = notice
        compacted.text = compacted.text?.replacingOccurrences(of: "inbox_item_id: release-event\n", with: "")
        #expect(ChatLines.mergeFeed(build([compacted]), [matching], compactBackgroundSources: true)
            .contains { $0.id == "feed-matching" })

        notice.source = nil
        let ownerLines = ChatLines.mergeFeed(build([notice]), feed, compactBackgroundSources: true)
        #expect(ownerLines.contains { $0.id == "feed-matching" })
    }

    @Test(arguments: [nil, false, true] as [Bool?])
    func routineRelayRepliesFoldWithUnifiedBackgroundBoundary(relayPreference: Bool?) throws {
        let answer = item(2, text: "The delegated check finished"), items = [relayed(), answer]
        let lines = build(items, relayPreference: relayPreference)
        let fold = try #require(folded(lines))
        #expect(roundMember(fold.line)?.holds(answer.id) == true)
        #expect(folded(build(items, background: false, relayPreference: relayPreference)) == nil)
        #expect(folded(build(items, main: false, relayPreference: relayPreference)) != nil)
        var direct = item(3, role: "user", text: "What was the result?")
        direct.clientMsgID = "synthetic-user-result"
        let directAnswer = item(4, text: "Here is your requested result.")
        let pending = build(items + [direct, directAnswer, relayed(5)], relayPreference: relayPreference)
        #expect(pending.contains { if case .row(.assistant(let shown)) = $0.content { shown.id == directAnswer.id } else { false } })
    }

    @Test(arguments: [
        #"{"status":"done","awaits_reply":true}"#,
        #"{"status":"done","turn_error_kind":"model_refusal"}"#,
        #"{"status":"blocked"}"#,
        #"{"status":"interrupted"}"#
    ])
    func ownerQuestionsAndAbnormalSessionMarkersStayVisible(_ fields: String) throws {
        let wire = #"{"machine_id":"fixture","session_id":"main","state":"idle","# + fields.dropFirst()
        let session = try JSON.decoder.decode(Session.self, from: Data(wire.utf8))
        let lines = build([relayed(), item(2, text: "Please choose the next step.")],
                          relayPreference: true, latestNeedsAttention: ChatLines.needsReplyAttention(session))
        #expect(folded(lines) == nil)
    }

    @Test func hostFailureCanOverrideASilentRelayReceipt() {
        var finish = item(2, kind: .toolUse)
        finish.toolName = "mcp__persona__supervision_finish"
        finish.toolUseID = "synthetic-silent-finish"
        var receipt = item(3, role: "user", kind: .toolResult, text: #"{"visibility":"silent"}"#)
        receipt.toolUseID = finish.toolUseID
        let reply = item(4, text: "The host reported a failure after this reply.")
        let blocks = ChatStore.rebuild([relayed(), finish, receipt, reply], settled: nil).blocks
        func projection(attention: Bool) -> ChatLines.Projection {
            ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                      foldRoutineRelayReplies: true, latestReplyNeedsAttention: attention)
                .projection(blocks, live: nil)
        }
        let failed = projection(attention: true)
        #expect(failed.activity.isEmpty)
        #expect(failed.timeline.contains { $0.holds(reply.id) })

        // Without an attention signal, the same canonical silent round still belongs in Background activity.
        let ordinary = projection(attention: false)
        #expect(ordinary.timeline.isEmpty)
        #expect(ordinary.activity.count == 1)
    }

    @Test func mainRelayReplyStaysFoldedAndInspectable() throws {
        let items = [relayed(), item(2, text: "The delegated check finished")]
        let lines = build(items, relayPreference: true)
        let fold = try #require(folded(lines))
        let round = try #require(roundMember(fold.line))
        guard case .supervision(_, let trace, _, _) = round.content else { return }
        #expect(trace.contains { $0.holds(items[1].id) })
        // Plan A: a leader conversation folds the same routine relay reply.
        #expect(folded(build(items, main: false, relayPreference: true)) != nil)
    }

    @Test(arguments: ["daily", "once"])
    func scheduledAndFollowUpRoundsFoldAndHideTheirPrompt(state: String) throws {
        let items = [scheduled(state: state), narration(2)]
        #expect(MessageSource.of(items[0])?.kind == (state == "daily" ? "patrol" : "followup"))
        let lines = build(items)
        let fold = try #require(folded(lines))
        #expect(lines.count == 1)
        let opened = build(items, open: [fold.line.id])
        #expect(!opened.contains { if case .supervisionInput = $0.content { true } else { false } })
        let input = try #require(opened.first { if case .row(.user) = $0.content { true } else { false } })
        #expect(input.hidesPrompt)
        // Plan A: the final result folds with the round and the scheduled prompt stays hidden when opened.
        let reply = item(2, text: "The examples are ready.")
        let completed = build([scheduled(state: state), reply])
        let completedFold = try #require(folded(completed))
        #expect(roundMember(completedFold.line)?.holds(reply.id) == true)
        let openedCompleted = build([scheduled(state: state), reply], open: [completedFold.line.id])
        #expect(openedCompleted.first { if case .row(.user) = $0.content { true } else { false } }?.hidesPrompt == true)
        // Explicit notification keeps the prompt hidden too.
        var notify = item(3, kind: .toolUse)
        notify.toolName = "mcp__persona__notify_user"
        notify.toolUseID = "synthetic-notify"
        var sent = item(4, role: "user", kind: .toolResult, text: "sent")
        sent.toolUseID = notify.toolUseID
        let shown = build([scheduled(state: state), notify, sent, item(5)])
        #expect(folded(shown) == nil)
        #expect(shown.first { if case .row(.user) = $0.content { true } else { false } }?.hidesPrompt == true)
    }

    @Test func runningLiveTailRoundStaysExpanded() throws {
        let lines = build([relayed(), item(2)], active: true)
        #expect(folded(lines) == nil)
        #expect(lines.contains { if case .row(.assistant(let shown)) = $0.content { shown.id == "synthetic-2#0" } else { false } })
        #expect(!ChatLines.hidesLiveSupervision(lines, open: []))
    }

    @Test func settledAskUserRoundAutoCollapsesWhileActiveCardStaysShown() throws {
        let items = [relayed()] + askUser(2)
        // A settled card (receipt present, no longer pending) collapses into the unified background summary.
        let settled = build(items)
        let fold = try #require(folded(settled))
        let round = try #require(roundMember(fold.line))
        #expect(round.backgroundCategory == .settledApproval)
        #expect(!settled.contains { if case .row(.user) = $0.content { true } else { false } })
        // An active pending interaction or tool call keeps the card fail-visible and expanded.
        let root = ChatStore.rebuild(items, settled: nil).blocks
        for pending in [BackgroundFoldPending(interactionIDs: ["ix-active"]), BackgroundFoldPending(toolUseIDs: ["synthetic-ask"])] {
            var cards = askUser(2)
            cards[1].text = #"{"interaction_id":"ix-active"}"#
            let activeItems = [relayed()] + cards
            let active = ChatLines(openWork: [], foldSupervision: true, foldBackground: true, main: true,
                                   activePending: pending).build(ChatStore.rebuild(activeItems, settled: nil).blocks, live: nil)
            #expect(folded(active) == nil)
            #expect(active.contains { if case .row(.user) = $0.content { true } else { false } })
        }
        _ = root
        // Only a successful call counts: a failed one leaves the round folded without a settled approval.
        var failed = askUser(2)
        failed[1].isError = true
        let failedFold = try #require(folded(build([relayed()] + failed)))
        #expect(try #require(roundMember(failedFold.line)).backgroundCategory == .conversation)
    }

    /// Persona continuing the user's own work keeps the answer shown: a usage-limit continuation, a wake-up, an
    /// untitled follow-up.
    @Test(arguments: ["limit_continue", "wake", "untitled"])
    func continuationOfTheUsersWorkStaysShown(state: String) {
        var question = item(1, role: "user", text: "Synthetic question")
        question.clientMsgID = "synthetic-client"
        var continued = item(3, role: "user", text: "Synthetic continuation")
        if state == "untitled" {
            continued.source = .object(["kind": .string("followup")])
        } else {
            continued.injected = Injected(kind: "followup", state: state, title: state == "wake" ? "Synthetic build" : nil,
                                          line: "Synthetic one-line notice")
        }
        #expect(folded(build([question, item(2), continued, item(4, text: "Synthetic final answer")])) == nil)
    }

    @Test func queuedUserMessageNeverJoinsTheRound() throws {
        var next = item(3, role: "user", text: "A genuine queued message")
        next.queued = true
        next.clientMsgID = "synthetic-sent-by-app"
        let items = [relayed(), narration(2), next, item(4)]
        // The store keeps the queued message in the same turn; the lines cut it out of the round.
        #expect(ChatStore.rebuild(items, settled: nil).blocks.count == 1)
        let lines = build(items)
        #expect(lines.count == 3)
        let fold = try #require(folded(lines))
        #expect(fold.line.id == lines[0].id)
        #expect(lines[1].holds(next.id))
        #expect(lines[2].holds("synthetic-4#0"))
    }

    @Test func recapsInsideStayInside() throws {
        let lines = build([scheduled(state: "daily"), narration(2), item(3, kind: .recap), narration(4)])
        #expect(lines.count == 1)
        let fold = try #require(folded(lines))
        let round = try #require(fold.line.backgroundMemberRound)
        guard case .supervision(_, let trace, _, _) = round.content else { return }
        #expect(trace.contains { if case .row(.recap) = $0.content { true } else { false } })
        #expect(trace.last?.holds("synthetic-4#0") == true)
    }

    // MARK: The switch and other conversations

    @Test func switchOffLooksExactlyAsBefore() {
        for items in [[relayed(), item(2)], [scheduled(state: "daily"), item(2)], [scheduled(state: "once"), item(2)]] {
            let off = build(items, background: false)
            let before = ChatLines(openWork: []).build(ChatStore.rebuild(items, settled: nil).blocks, live: nil)
            #expect(folded(off) == nil)
            #expect(off.map(\.id) == before.map(\.id))
            let hides = off.contains(where: \.hidesPrompt)
            #expect(!hides)
        }
    }

    @Test func onlyTheMainAndLeaderAssistantConversationsFold() {
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "main", main: "main", on: true))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "side", main: "main", on: true))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "main", main: "main", on: false))
        #expect(!ChatLines.foldsBackground(assistant: false, conversation: "main", main: "main", on: true))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "", main: nil, on: true))
        // A leader conversation folds exactly like the main one; another side conversation never does (#6595).
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "lead-1", main: "main", on: true, leaders: ["lead-1", "lead-2"]))
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "lead-2", main: "main", on: true, leaders: ["lead-1", "lead-2"]))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "side", main: "main", on: true, leaders: ["lead-1"]))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "lead-1", main: "main", on: false, leaders: ["lead-1"]))
        // A missing main still lets a leader fold, and an empty conversation id never does.
        #expect(ChatLines.foldsBackground(assistant: true, conversation: "lead-1", main: nil, on: true, leaders: ["lead-1"]))
        #expect(!ChatLines.foldsBackground(assistant: true, conversation: "", main: nil, on: true, leaders: [""]))
    }

    @Test func aLeaderConversationFoldsTheSameRoundsTheMainChatDoes() throws {
        // The gate on for a leader id drives the same builder option; a relayed round and a patrol round fold while the
        // owner's own exchange stays a normal line.
        var owner = item(5, role: "user", text: "A real request"); owner.clientMsgID = "owner-1"
        let items = [relayed(1), narration(2), scheduled(3, state: "daily"), narration(4), owner, item(6)]
        let lines = build(items, background: true, main: false)
        let sources = lines.flatMap { line -> [MessageSource?] in
            if case .backgroundGroup(_, let members, _, _) = line.content {
                return members.compactMap { member in
                    if case .round(let round) = member, case .supervision(_, _, _, let source) = round.content { return source }
                    return nil
                }
            }
            if case .supervision(_, _, _, let source) = line.content { return [source] }
            return []
        }
        #expect(sources.map { $0?.kind } == ["conversation", "patrol"])
        // the owner's exchange stays outside the folded rounds
        #expect(lines.contains { line in if case .row = line.content { true } else { false } })
        // The same transcript with folding off keeps every exchange open.
        let open = build(items, background: false)
        #expect(open.allSatisfy { line in if case .supervision = line.content { false } else { true } })
    }

    @Test func quietSupervisionRoundsStillOpenToTheirInput() throws {
        var input = item(1, role: "user", text: "Synthetic supervision input")
        input.injected = Injected(kind: "system", state: "supervise", line: "Synthetic supervision", level: "triage")
        let lines = build([input, narration(2)])
        let fold = try #require(folded(lines))
        #expect(fold.source == nil)
        #expect(build([input, narration(2)], open: [fold.line.id]).contains { if case .supervisionInput = $0.content { true } else { false } })
    }

    // MARK: A finished reply (#10440) and the main conversation's supervision (#22931, #24154)

    private func supervisionDigest(_ seq: Int = 1) -> Item {
        var input = item(seq, role: "user", text: "Synthetic supervision digest")
        input.injected = Injected(kind: "system", state: "supervise", line: "Synthetic supervision", level: "triage")
        return input
    }

    /// The main conversation's supervision round ends with a reply and no finish receipt: it stays folded, its digest
    /// unshown, since only an explicit promotion shows such a round there, as on the web (#22931).
    @Test func mainSupervisionRoundWithAReplyButNoReceiptStaysFolded() throws {
        let items = [supervisionDigest(), item(2)]
        let fold = try #require(folded(build(items)))
        #expect(fold.source == nil)
        #expect(!build(items).contains { if case .supervisionInput = $0.content { true } else { false } })
    }

    /// Plan A (#36137): every non-user round without an active owner demand folds, in a leader conversation too;
    /// a substantive final reply no longer splits or keeps the round visible.
    @Test func aLeaderConversationFoldsASupervisionRoundsFinalReply() throws {
        let fold = try #require(folded(build([supervisionDigest(), item(2)], main: false)))
        #expect(roundMember(fold.line)?.holds("synthetic-2#0") == true)
    }

    /// Plan A (#36137): a sourced background round ending with a substantive reply folds in the main conversation as
    /// well; the reply stays inside the expandable round instead of opening it.
    @Test func aSourcedBackgroundRoundsFinalReplyFoldsUnderTheUnifiedBoundary() throws {
        let fold = try #require(folded(build([relayed(1), item(2)])))
        #expect(roundMember(fold.line)?.holds("synthetic-2#0") == true)
    }

    /// A folded round sits at its own time among the hub's cards: a card from before the round above it, one from after
    /// it below. Without the round's time the older cards went below the folded line, and the newest round showed above
    /// the cards before it (#24154).
    @Test func aFoldedRoundSitsAtItsTimeAmongFeedCards() throws {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        var first = item(1, role: "user", text: "Synthetic user message")
        first.ts = t0
        var answer = item(2)
        answer.ts = t0.addingTimeInterval(10)
        var digest = supervisionDigest(3)
        digest.ts = t0.addingTimeInterval(600)
        var reply = item(4)
        reply.ts = t0.addingTimeInterval(610)
        let earlier = FeedItem(id: "earlier-task", conversation: "c1", at: t0.addingTimeInterval(300), kind: .task, ref: "t1", body: nil)
        let later = FeedItem(id: "later-task", conversation: "c1", at: t0.addingTimeInterval(900), kind: .task, ref: "t2", body: nil)
        let merged = ChatLines.mergeFeed(build([first, answer, digest, reply]), [earlier, later])
        let ids = merged.map(\.id)
        let fold = try #require(folded(merged)).line.id
        let card = try #require(ids.firstIndex(of: "feed-earlier-task"))
        let round = try #require(ids.firstIndex(of: fold))
        let next = try #require(ids.firstIndex(of: "feed-later-task"))
        #expect(card < round && round < next, "\(ids)")
    }

    // MARK: Needs You

    private func task(_ id: String) -> ActionTrayContent.Row { .entry(.task(id: id, status: .needsYou, agents: 1)) }

    @Test func needsYouGroupsBySupervisingConversation() {
        let rows: [ActionTrayContent.Row] = [.ask(.init(id: "own", title: "Synthetic ask")), task("t1"), task("t2"), .entry(.plan(id: "p1")),
                                             task("t3"), task("t4"), task("t5")]
        let origins = ["t1": "main", "t2": "leader-a", "t3": "leader-b", "t4": "leader-a"]
        let groups = ActionTrayContent.grouped(rows, conversation: "main", origin: { origins[$0] },
                                               title: { $0 == "leader-a" ? "Release review" : nil })
        #expect(groups.map(\.id) == ["", "leader-a", "leader-b"])
        #expect(groups.map(\.title) == [nil, "Release review", String(localized: "Another conversation")])
        #expect(groups[0].rows.map(\.id) == ["ask:own", "task:t1", "plan:p1", "task:t5"])
        #expect(groups[1].rows.map(\.id) == ["task:t2", "task:t4"])
        #expect(groups.flatMap(\.rows).count == rows.count)
    }

    @Test func needsYouStaysOneListWithOneSupervisorOrTheSwitchOff() {
        let rows = [task("t1"), task("t2")]
        // One other supervisor only, or only the conversation's own: one group, no headers.
        #expect(ActionTrayContent.grouped(rows, conversation: "main", origin: { _ in "leader-a" }, title: { _ in "A" }).isEmpty)
        #expect(ActionTrayContent.grouped(rows, conversation: "main", origin: { _ in "main" }, title: { _ in "A" }).isEmpty)
        var content = ActionTrayContent()
        content.needsYou = rows
        let origins = ["t1": "main", "t2": "leader-a"]
        content.groupNeedsYou(false, conversation: "main", origin: { origins[$0] }, title: { _ in nil })
        #expect(content.needsYouGroups.isEmpty)
        content.groupNeedsYou(true, conversation: "main", origin: { origins[$0] }, title: { _ in nil })
        #expect(content.needsYouGroups.count == 2)
        #expect(content.count(.needsYou) == 2)
    }

    @Test func aFailedOrBlockedReplyShowsOnlyTheAffectedExchange() {
        let first = item(2, text: "First result"), second = item(4, text: "Second result")
        let lines = build([relayed(1), first, relayed(3), second, relayed(5)], relayPreference: true, latestNeedsAttention: true)
        let visible = lines.compactMap { line -> String? in
            if case .row(.assistant(let item)) = line.content { return item.id }
            return nil
        }
        #expect(visible == [second.id])
        #expect(folded(lines)?.line.holds(first.id) == true)
    }

    @Test func aCutOffRelayShowsItsUsualErrorCard() {
        let failure = item(2, text: "API Error: 529 overloaded")
        let lines = build([relayed(), failure], relayPreference: true)
        #expect(lines.contains { if case .apiError(let item, _, _) = $0.content { item.id == failure.id } else { false } })
    }

    // MARK: The setting

    @Test func routineReplyPreferenceDoesNotWriteWhileBackgroundFoldingIsOff() async throws {
        let hub = FakeHub()
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(.demo)
        let path = "/api/v1/assistant"
        let expanded = #"{"machine_id":"m","launcher":"","cwd":"/tmp","conversations":[],"main_background_folded":false,"fold_routine_relay_replies":true}"#
        let folded = #"{"machine_id":"m","launcher":"","cwd":"/tmp","conversations":[],"main_background_folded":true,"fold_routine_relay_replies":true}"#
        let relayOff = #"{"machine_id":"m","launcher":"","cwd":"/tmp","conversations":[],"main_background_folded":true,"fold_routine_relay_replies":false}"#
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(expanded.utf8)))

        await model.setRoutineRelayReplies(false)
        #expect(hub.sent("PUT", path).isEmpty)
        #expect(model.assistantConfig?.foldRoutineRelayReplies == true)

        hub.on("PUT", path, json: folded)
        await model.setMainBackgroundFolded(true)
        #expect(model.assistantConfig?.foldRoutineRelayReplies == true)

        hub.on("PUT", path, json: relayOff)
        await model.setRoutineRelayReplies(false)
        #expect(hub.sent("PUT", path).count == 2)
        #expect(model.assistantConfig?.foldRoutineRelayReplies == false)
    }

    @Test func settingDecodesOnWhenMissing() throws {
        func decode(_ json: String) throws -> APIClient.AssistantState {
            try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
        }
        let old = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[]}"#)
        #expect(old.mainBackgroundFolded == nil)
        #expect(old.foldRoutineRelayReplies == nil)
        for value in [true, false] {
            let data = Data("{\"machine_id\":\"box\",\"launcher\":\"claude\",\"cwd\":\"/a\",\"conversations\":[],\"fold_routine_relay_replies\":\(value)}".utf8)
            #expect(try JSON.decoder.decode(APIClient.AssistantState.self, from: data).foldRoutineRelayReplies == value)
            let write = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(foldRoutineRelayReplies: value))) as? [String: Bool]
            #expect(write == ["fold_routine_relay_replies": value])
        }
        #expect(old.backgroundFolded)
        let off = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"main_background_folded":false}"#)
        #expect(off.mainBackgroundFolded == false && !off.backgroundFolded)
        let body = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(mainBackgroundFolded: false))) as? [String: Any]
        #expect(body?["main_background_folded"] as? Bool == false)
        let other = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(timezone: "UTC"))) as? [String: Any]
        #expect(other?["main_background_folded"] == nil)
    }

    @Test func interjectBackgroundDecodesAbsentOnOffAndEncodesSparsely() throws {
        func decode(_ json: String) throws -> APIClient.AssistantState {
            try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
        }
        let olderHub = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[]}"#)
        #expect(olderHub.interjectBackground == nil)
        for value in [false, true] {
            let state = try decode("{\"machine_id\":\"box\",\"launcher\":\"claude\",\"cwd\":\"/a\",\"conversations\":[],\"interject_background\":\(value)}")
            #expect(state.interjectBackground == value)
            let write = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(interjectBackground: value))) as? [String: Any]
            #expect(write?["interject_background"] as? Bool == value && write?.count == 1)
        }
        let unrelated = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(timezone: "UTC"))) as? [String: Any]
        #expect(unrelated?["interject_background"] == nil)
    }
    // MARK: Unified Plan A boundary (#36137)

    @Test func settledNonUserRoundsMergeIntoOneContiguousBackgroundGroup() throws {
        let patrolAnswer = item(11, text: "patrol checked things")
        let reviewUse = toolUse(21, "mcp__persona__task_review", id: "review-close-10",
                                input: .object(["verdict": .string("accepted"), "summary": .string("all checks pass")]))
        let reviewResult = toolResult(22, of: reviewUse, text: "验收通过，任务已自主关单。")
        let reviewAnswer = item(23, text: "已完成验收并关闭任务，无需你操作。")
        let planUse = toolUse(31, "mcp__persona__task_plan", id: "plan-dispatch",
                              input: .object(["plan_id": .string("plan-done-1")]))
        let planResult = toolResult(32, of: planUse, text: #"{"plan_id":"plan-done-1","state":"completed","dispatched":3}"#)
        let planAnswer = item(33, text: "Dispatched 3 tasks — 3 completed.")
        let followUp = scheduled(40, state: "once")
        let followUpAnswer = item(41, text: "The follow-up report is ready.")
        let relay = relayed(50)
        let relayAnswer = item(51, text: "The other conversation finished its research.")
        var owner = item(60, role: "user", text: "A real owner follow-up")
        owner.clientMsgID = "synthetic-owner-60"
        let items: [Item] = [
            item(1, role: "user", text: "Synthetic real question"), item(2, text: "Synthetic real answer"),
            scheduled(10, state: "daily"), patrolAnswer,
            supervised(20, text: "Supervise synthetic acceptance"), reviewUse, reviewResult, reviewAnswer,
            supervised(30, text: "Dispatch synthetic plan"), planUse, planResult, planAnswer,
            followUp, followUpAnswer,
            relay, relayAnswer,
            owner, item(61, text: "Synthetic owner answer"),
        ]
        let lines = build(items)
        #expect(lines.count == 5)
        let group = try #require(lines.first { if case .backgroundGroup = $0.content { true } else { false } })
        guard case .backgroundGroup(_, let members, _, let summary) = group.content else { return }
        #expect(members.count == 5)
        #expect(summary.total == 5)
        let counts = Dictionary(uniqueKeysWithValues: summary.parts.map { ($0.category, $0.count) })
        #expect(counts[.patrol] == 2 && counts[.settledApproval] == 2 && counts[.conversation] == 1)
        // Neither the acceptance closeout, the dispatch summary, the follow-up report nor the relay answer opens
        // the group; each stays inside the single expandable background round.
        let rows = lines.compactMap { line -> Item? in
            if case .row(.assistant(let item)) = line.content { return item }
            return nil
        }
        #expect(rows.allSatisfy { $0.id == "synthetic-2#0" || $0.id == "synthetic-61#0" })
        for hidden in [patrolAnswer, reviewAnswer, planAnswer, followUpAnswer, relayAnswer] {
            #expect(!lines.contains { $0.id == hidden.id })
        }
    }

    @Test func openStartCardSplitsTheBackgroundGroupAndStaysVisible() throws {
        let reviewUse = toolUse(21, "mcp__persona__task_review", id: "review-1",
                                input: .object(["verdict": .string("accepted")]))
        let planOpening = supervised(30, text: "Dispatch synthetic plan")
        let planUse = toolUse(31, "mcp__persona__task_plan", id: "plan-dispatch",
                              input: .object(["plan_id": .string("plan-done-1")]))
        let planResult = toolResult(32, of: planUse, text: #"{"plan_id":"plan-done-1","state":"completed","dispatched":3}"#)
        let items: [Item] = [
            scheduled(10, state: "daily"), item(11, text: "patrol report"),
            supervised(20, text: "Supervise acceptance"), reviewUse,
            toolResult(22, of: reviewUse, text: "验收通过"),
            planOpening, planUse, planResult, item(33, text: "Dispatched 3 tasks — 3 completed."),
            scheduled(40, state: "once"), item(41, text: "follow-up report"),
            relayed(50), item(51, text: "relay answer"),
        ]
        let lines = build(items, pending: BackgroundFoldPending(planIDs: ["plan-done-1"]))
        let groups = lines.filter { if case .backgroundGroup = $0.content { true } else { false } }
        #expect(groups.count == 2)
        #expect(lines.contains { if case .row(.user(let item)) = $0.content { item.id == planOpening.id } else { false } })
        #expect(!groups.contains { group in
            if case .backgroundGroup(_, let members, _, _) = group.content {
                return members.contains { member in
                    if case .round(let round) = member { return round.holds(planOpening.id) }
                    return false
                }
            }
            return false
        })
    }

    @Test func plainTextStartReceiptWithActivePlanStaysVisibleAndSettledPlanFolds() throws {
        let opening = supervised(10)
        let use = toolUse(11, "mcp__persona__task_plan", id: "plan-plain",
                          input: .object(["plan_id": .string("plan-start-7")]))
        let result = toolResult(12, of: use,
                                text: "Plan plan-start-7 needs the user's Start on its card; nothing has started through this call.")
        let items = [opening, use, result]
        for pending in [BackgroundFoldPending(planIDs: ["plan-start-7"]), BackgroundFoldPending(toolUseIDs: ["plan-plain"])] {
            let active = build(items, pending: pending)
            #expect(folded(active) == nil)
            #expect(active.contains { if case .row(.user(let item)) = $0.content { item.id == opening.id } else { false } })
        }
        let settled = try #require(folded(build(items)))
        #expect(try #require(roundMember(settled.line)).backgroundCategory == .settledApproval)
    }

    @Test func taskReviewBoundariesStayVisibleAndAutonomousAcceptanceFolds() throws {
        func review(_ verdict: String, userCheck: Bool = false) -> (use: Item, result: Item) {
            var input: [String: JSONValue] = ["verdict": .string(verdict)]
            if userCheck { input["user_check"] = .bool(true) }
            let use = toolUse(11, "mcp__persona__task_review", id: "review-1", input: .object(input))
            return (use, toolResult(12, of: use, text: #"{"background":true}"#))
        }
        for (verdict, userCheck) in [("needs_user", false), ("accepted", true)] {
            let call = review(verdict, userCheck: userCheck)
            let lines = build([supervised(10), call.use, call.result, item(13, text: "Please confirm.")])
            #expect(folded(lines) == nil)
            #expect(lines.contains { if case .row(.user(let item)) = $0.content { item.id == "synthetic-10#0" } else { false } })
        }
        // Autonomous acceptance folds even without a background marker, prose conclusion or user_check.
        let accepted = review("accepted")
        let acceptedLines = build([supervised(20), accepted.use, accepted.result, item(23, text: "Done automatically.")])
        let acceptedFold = try #require(folded(acceptedLines))
        #expect(try #require(roundMember(acceptedFold.line)).backgroundCategory == .settledApproval)
        // Clipped or non-object arguments fail closed.
        var clipped = accepted.use
        clipped.fullSize = 128
        #expect(folded(build([supervised(30), clipped, accepted.result])) == nil)
        var malformed = accepted.use
        malformed.toolInput = .array([])
        #expect(folded(build([supervised(40), malformed, accepted.result])) == nil)
        // A parked review the server escalated to the owner stays visible; an internal parked review folds.
        let escalated = review("parked")
        #expect(folded(build([supervised(50), escalated.use,
                              toolResult(51, of: escalated.use, text: "The owner was asked whether to postpone it until tomorrow.")])) == nil)
        let internalParked = review("parked")
        let internalFold = try #require(folded(build([supervised(60), internalParked.use,
                                                       toolResult(61, of: internalParked.use, text: #"{"background":true,"verdict":"parked"}"#)])))
        #expect(try #require(roundMember(internalFold.line)).backgroundCategory == .settledApproval)
    }

    @Test func escalationOwnerBoundaryMatchesServer() throws {
        func escalation(_ text: String) -> [Item] {
            let use = toolUse(11, "mcp__persona__ask_escalate", id: "escalate-1", input: .object([:]))
            return [supervised(10), use, toolResult(12, of: use, text: text)]
        }
        #expect(folded(build(escalation("Escalated to the owner for a decision."))) == nil)
        #expect(folded(build(escalation(#"{"background":true,"message":"climbed"}"#))) != nil)
        #expect(folded(build(escalation("The card went one level up its custody chain, to conv-9."))) != nil)
    }

    @Test func ownerRequestQuoteRelayStaysVisibleWhilePlainRelayFolds() throws {
        let relayBody = """
            <persona-context kind="context" title="来自对话「Research」">
            这条消息不是用户本人发的，是 Persona 的另一段对话（conv-a）用 conversation_send 发来的，第 1 跳（最多 3 跳）。
            按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 conv-a；只是确认收到就不要回，免得两段对话来回发。
            </persona-context>
            """
        let quoted = relayBody + "\n" + """
            <persona-context kind="owner-request" message_id="m-1">
            ship it
            </persona-context>
            """
        #expect(MessageSource.hasOwnerRequestContext(quoted))
        #expect(MessageSource.of(item(1, role: "user", text: quoted))?.kind == "conversation")
        #expect(folded(build([item(1, role: "user", text: quoted), item(2, text: "Relayed answer")])) == nil)
        #expect(!MessageSource.hasOwnerRequestContext(relayBody))
        #expect(folded(build([item(1, role: "user", text: relayBody), item(2, text: "Relayed answer")])) != nil)
    }

    @Test func backgroundFoldConsumesPlacementLeafAndFallsBackToLegacySetting() {
        #expect(AppModel.backgroundFolded(placement: true, assistant: false))
        #expect(!AppModel.backgroundFolded(placement: false, assistant: true))
        #expect(!AppModel.backgroundFolded(placement: nil, assistant: false))
        #expect(AppModel.backgroundFolded(placement: nil, assistant: true))
        #expect(AppModel.backgroundFolded(placement: nil, assistant: nil))
    }

}
