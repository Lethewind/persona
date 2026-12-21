import Foundation
import SwiftUI
import Testing
@testable import Persona
import PersonaWire

/// Inbox phase 1 (docs/assistant/inbox.md): the new item fields as the hub sends them (the phase's fixture, every
/// state), the sections they put an item in, what a row says, where a chain entry goes, and the suggestion's buttons
/// against a hub in memory.
@MainActor
struct InboxEventsTests {
    /// Fixtures/inbox-events.json: the phase's fixture, one event in every state (made-up people and companies).
    nonisolated static let fixture: Data = {
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        return (try? Data(contentsOf: here.appending(path: "Fixtures/inbox-events.json"))) ?? Data()
    }()

    private func items() throws -> [String: InboxItem] {
        let list = try JSON.decoder.decode(InboxListing.self, from: Self.fixture).items
        #expect(list.count == 9)
        return Dictionary(list.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
    }

    private static func item(_ json: String) throws -> InboxItem {
        try JSON.decoder.decode(InboxItem.self, from: Data(json.utf8))
    }

    private static let base = #""id":"lark:f1:1","source":"lark","kind":"dm","account":"feishu","account_name":"飞书","title":"t","preview":"p","count":1"#

    // MARK: An assistant row's Markdown (#9041)

    private static let assistant = #""id":"assistant:a1","source":"assistant","kind":"assistant_post","account":"assistant","account_name":"助手","title":"每日早报","count":1"#

    /// A hub that keeps the post's Markdown as `body`: the detail draws it, the row's lines are the hub's plain words.
    @Test func assistantRowDrawsItsBody() throws {
        let it = try Self.item("{" + Self.assistant + #","preview":"早报 · 周一 结论：上午一节课…","summary":"早报 · 周一 结论：上午一节课。 今天的课 辅导课 10:30","body":"**早报 · 周一**\n结论：上午一节课。\n\n**今天的课**\n- 辅导课 10:30"}"#)
        #expect(it.body == "**早报 · 周一**\n结论：上午一节课。\n\n**今天的课**\n- 辅导课 10:30")
        #expect(it.markdownBody == it.body && !it.markdownInSummary)
        #expect(it.lineSummary == it.summary && it.linePreview == it.preview)
        #expect(it.repeatsSummary, "a long summary's preview is its first words with an ellipsis: drawn once")
        #expect(it.onlyTitleAndSummary("每日早报\n" + (it.body ?? "")), "a context of the title and the body adds nothing")
    }

    /// A row from a hub before #9041: its summary is the Markdown run into one line, drawn as Markdown in the detail and
    /// without the marks in the list.
    @Test func olderAssistantRowLosesItsMarksInLines() throws {
        let raw = "**早报 · 周一** 结论：上午一节课。 **今天的课** - **辅导课：10:30–12:20** - 有小测，不补…"
        let it = try Self.item("{" + Self.assistant + #","preview":"**早报 · 周一** 结论：上午一节课。 **今天的课** - **辅导…","summary":""# + raw + #""}"#)
        #expect(it.markdownInSummary && it.markdownBody == raw)
        #expect(it.lineSummary == "早报 · 周一 结论：上午一节课。 今天的课 辅导课：10:30–12:20 有小测，不补…")
        #expect(it.linePreview == "早报 · 周一 结论：上午一节课。 今天的课 辅导…")
        #expect(it.repeatsSummary)
        #expect(InboxItem.withoutMarks("今天的课 - **辅导课** 本周要交*…") == "今天的课 辅导课 本周要交…", "a mark the cut left alone goes too")
    }

    /// Any other row keeps its AI summary as it is, dashes and all, and has no Markdown text.
    @Test func otherRowsKeepTheirSummary() throws {
        let it = try Self.item("{" + Self.base + #","summary":"10:00 - 11:00 **评审** 改期"}"#)
        #expect(it.markdownBody == nil && !it.markdownInSummary)
        #expect(it.lineSummary == "10:00 - 11:00 **评审** 改期" && it.linePreview == "p")
    }

    // MARK: Decoding and sections

    @Test func replyPublisherUsesTheLocalizedNameThenTheID() throws {
        let item = try Self.item(#"{\#(Self.base),"suggestion":{"version":1,"kind":"reply","text":"OK","published_by_extension":"  notes  ","published_by_extension_name":" Notes Plus\n"}}"#)
        var suggestion = try #require(item.currentSuggestion)
        #expect(suggestion.publishedByExtension == "  notes  ")
        #expect(suggestion.publishedByExtensionName == " Notes Plus\n")
        #expect(suggestion.replyPublisher == "Notes Plus")
        suggestion.publishedByExtensionName = " \n"
        #expect(suggestion.replyPublisher == "notes")
        suggestion.publishedByExtensionName = nil
        #expect(suggestion.replyPublisher == "notes")
        suggestion.publishedByExtension = "\t"
        suggestion.publishedByExtensionName = " "
        #expect(suggestion.replyPublisher == nil)
        suggestion.publishedByExtensionName = "Notes Plus"
        suggestion.kind = "conclusion"
        #expect(suggestion.replyPublisher == nil)
    }

    @Test func watchAttributesOnlyTheMirroredReply() throws {
        var item = try Self.item(#"""
        {\#(Self.base),"agent":{"state":"drafted","draft":"OK"},
         "suggestion":{"version":1,"kind":"reply","text":"OK","published_by_extension":" notes "}}
        """#)
        let draft = try #require(item.agentDraft)
        #expect(WatchInboxText.replyPublisher(for: draft, in: item) == "notes")
        #expect(WatchInboxText.replyPublisher(for: "New draft", in: item) == nil)
        item.suggestion?.publishedByExtension = nil
        #expect(WatchInboxText.replyPublisher(for: draft, in: item) == nil)
        item.suggestion = nil
        #expect(WatchInboxText.replyPublisher(for: draft, in: item) == nil)
    }

    @Test(arguments: [DynamicTypeSize.large, .xxxLarge])
    func replyCardLimitsAttributionToOneLine(size: DynamicTypeSize) throws {
        let item = try Self.item(#"{\#(Self.base),"suggestion":{"version":1,"kind":"reply","text":"OK"}}"#)
        let suggestion = try #require(item.currentSuggestion)
        #expect(suggestion.replyPublisher == nil)
        let model = model(FakeHub(), Applied())
        func height(_ name: String?) throws -> Int {
            var draft = suggestion
            draft.publishedByExtensionName = name
            let card = InboxSuggestionCard(item: item, suggestion: draft, model: model, edit: {})
            let renderer = ImageRenderer(content: card.frame(width: 320).environment(\.dynamicTypeSize, size))
            return try #require(renderer.cgImage).height
        }
        let plain = try height(nil)
        let named = try height("Notes")
        #expect(try height(" \n") == plain)
        #expect(named > plain)
        #expect(try height(String(repeating: "Notes ", count: 30)) == named)
    }

    /// Fixtures/inbox-events-live.json: what a hub on master listed for a made-up connector source (e2einbox), taken
    /// as it came: consecutive `handling` entries, `concluded`, bare source links, connector items.
    nonisolated static let live: Data = {
        let here = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        return (try? Data(contentsOf: here.appending(path: "Fixtures/inbox-events-live.json"))) ?? Data()
    }()

    @Test func decodesARealHubsListing() throws {
        let list = try JSON.decoder.decode(InboxListing.self, from: Self.live).items
        #expect(list.count == 6)
        let by = Dictionary(list.map { ($0.title, $0) }, uniquingKeysWith: { a, _ in a })
        for name in ["张三", "李四", "法务", "赵六"] { #expect(by[name]?.triage == .action, "\(name) needs you") }
        #expect(by["王五"]?.triage == .working && by["王五"]?.tier == "action")
        #expect(by["钱七"]?.triage == .fyi)
        #expect(list.allSatisfy { $0.isEvent && !$0.isDone })

        #expect(by["张三"]?.currentSuggestion?.kind == "reply" && by["张三"]?.suggestion?.version == 1)
        #expect(by["法务"]?.currentSuggestion?.kind == "agent" && by["法务"]?.suggestion?.version == 1)
        #expect(by["钱七"]?.currentSuggestion?.kind == "conclusion")
        #expect(InboxEventText.mark(try #require(by["李四"])) == .preparing)
        #expect(InboxEventText.mark(try #require(by["王五"])) == .working("等对方回复"))
        #expect(InboxEventText.mark(try #require(by["赵六"])) == .failed("AI 处理失败"))
        #expect(by["赵六"]?.handling?.error == "发送没有成功")

        let kinds = Set(list.flatMap { ($0.chain ?? []).map(\.kind) })
        #expect(kinds == ["received", "triaged", "handling", "confirmed", "sent", "failed", "concluded"])
        for it in list {
            let chain = try #require(it.chain)
            // A bare source link opens the source page; on the Mac, where the source is beside it, nothing more.
            #expect(InboxChainTarget.of(chain[0]) == .source(position: nil, uid: nil))
            #expect(InboxChainTarget.of(chain[0], sourceShown: true).navigates == false)
            // Every handling entry (two in a row once it suggests) opens the processing conversation.
            for e in chain where e.kind == "handling" {
                guard case .session(let key, manager: true) = InboxChainTarget.of(e) else { Issue.record("\(it.title): \(e.text)"); continue }
                #expect(key == it.handling?.sessionKey)
            }
        }
        // The badge counts Needs You only.
        #expect(list.filter { !$0.isDone && $0.triage == .action }.count == 4)
    }

    @Test func aConcludedEntryWithoutALinkOpensInPlace() {
        let e = InboxItem.ChainEntry(id: "c", kind: "concluded", text: "管理者的结论", detail: "不用回复")
        #expect(InboxChainTarget.of(e) == .inline)
        #expect(InboxEventText.symbol(e) == Theme.Icon.concluded)
    }

    @Test func decodesEveryStateOfTheFixture() throws {
        let all = try items()
        let reply = try #require(all["lark:oc_demo1:100"])
        #expect(reply.triage == .action && reply.isEvent)
        #expect(reply.suggestion?.version == 2 && reply.suggestion?.kind == "reply" && reply.suggestion?.isHandback == false)
        #expect(reply.recap?.hasPrefix("客户要周五前") == true)
        #expect(reply.handling?.state == "done" && reply.handling?.sessionKey == SessionKey(machineID: "m1", sessionID: "s-demo1"))
        let received = try #require(reply.chain?.first)
        #expect(received.kind == "received" && received.count == 3 && received.messages?.count == 3 && received.link?.position == "100")

        #expect(all["lark:oc_demo2:200"]?.urgent == true)
        #expect(all["lark:oc_demo3:300"]?.triage == .working) // status working, tier still action
        #expect(all["lark:oc_demo3:300"]?.tier == "action")
        #expect(all["lark:oc_demo3:300"]?.related?.first?.id == "mail:a1:review:55")
        #expect(all["mail:a1:ci:77"]?.triage == .working)
        #expect(all["mail:a1:contract:88"]?.chain?.first?.link?.uid == 88)
        #expect(all["lark:oc_demo6:600"]?.handling?.error == "处理超时了")
        #expect(all["lark:oc_demo7:700"]?.triage == .fyi)
        #expect(all["mail:a1:news:99"]?.triage == .noise)
        #expect(all["lark:oc_demo9:900"]?.isDone == true)
    }

    @Test func sectionsGoByStatusThenTier() throws {
        // An older hub: no status, the tier as before (none: Needs You).
        #expect(try Self.item("{\(Self.base)}").triage == .action)
        #expect(try Self.item("{\(Self.base),\"tier\":\"fyi\"}").triage == .fyi)
        // The hub's status wins; one this app does not know falls back to the tier.
        #expect(try Self.item("{\(Self.base),\"tier\":\"action\",\"status\":\"working\"}").triage == .working)
        #expect(try Self.item("{\(Self.base),\"tier\":\"noise\",\"status\":\"later\"}").triage == .noise)
        // `tier` never says In Progress: an odd one is Needs You, as an untriaged item.
        #expect(try Self.item("{\(Self.base),\"tier\":\"working\"}").triage == .action)
        #expect(InboxItem.Tier.allCases == [.action, .working, .fyi, .noise])
        // In Progress never folds; the others open and close from their titles.
        #expect(InboxItem.Tier.allCases.filter { !$0.folds } == [.working])
    }

    /// The badge (and the watch's Needs You) counts the Needs You section only: In Progress is out, an urgent one in.
    @Test func onlyNeedsYouCountsForTheBadge() throws {
        let open = try items().values.filter { !$0.isDone }
        let counted = Set(open.filter { $0.triage == .action }.map(\.id))
        #expect(counted == ["lark:oc_demo1:100", "lark:oc_demo2:200", "mail:a1:contract:88", "lark:oc_demo6:600"])
    }

    @Test func anOlderHubsItemIsNotAnEvent() throws {
        let old = try Self.item("{\(Self.base),\"tier\":\"action\",\"agent\":{\"state\":\"drafted\",\"draft\":\"好的\"}}")
        #expect(!old.isEvent && old.currentSuggestion == nil && InboxEventText.mark(old) == nil)
        #expect(old.agentDraft == "好的") // the old draft card draws it as before
    }

    @Test func aChainDecodesLeniently() throws {
        let it = try Self.item("""
        {\(Self.base),"chain":[
          {"id":"c1","at":"2026-11-05T10:00:00Z","kind":"teleported","text":"新的一种"},
          {"id":"c2","at":"2026-11-05T10:01:00Z","kind":"received","text":"收到","link":"oops","count":"three"},
          {"id":"c3","kind":"sent","text":"发了","link":{"type":"source","position":306}},
          {"kind":"handling","text":"管理者处理","link":{"type":"session","machine_id":"m1"}}
        ]}
        """)
        let chain = try #require(it.chain)
        #expect(chain.count == 4)
        #expect(chain[0].kind == "teleported" && InboxEventText.symbol(chain[0]) == Theme.Icon.dot)
        #expect(chain[1].link == nil && chain[1].count == nil && chain[1].text == "收到")
        #expect(chain[2].link?.position == "306" && chain[2].at == nil)
        #expect(!chain[3].id.isEmpty && chain[3].link?.sessionKey == nil)
        #expect(InboxChainTarget.of(chain[3]) == .nothing) // a session link without its session
    }

    // MARK: Rows

    @Test func rowsSayWhatTheEventIsAt() throws {
        let all = try items()
        #expect(InboxEventText.mark(all["lark:oc_demo1:100"]!) == .suggestion(kind: "建议回复", line: "可以，我周四下班前把报价发你。", symbol: Theme.Icon.reply))
        #expect(InboxEventText.mark(all["lark:oc_demo2:200"]!) == .preparing)
        #expect(InboxEventText.mark(all["lark:oc_demo3:300"]!) == .working("等对方回复"))
        #expect(InboxEventText.mark(all["mail:a1:ci:77"]!) == .working("Agent 在做"))
        #expect(InboxEventText.mark(all["mail:a1:contract:88"]!) == .suggestion(kind: "建议派 Agent", line: "对比新旧两版合同，列出改动的条款和风险", symbol: Theme.Icon.agents))
        #expect(InboxEventText.mark(all["lark:oc_demo6:600"]!) == .failed("AI 处理失败"))
        #expect(InboxEventText.mark(all["lark:oc_demo7:700"]!) == .suggestion(kind: "结论", line: "周报里你负责的两项都按计划，不用回复。", symbol: Theme.Icon.concluded))
        #expect(InboxEventText.mark(all["mail:a1:news:99"]!) == nil)
        #expect(InboxEventText.mark(all["lark:oc_demo9:900"]!) == nil) // done
    }

    /// On the iPhone's shell a chain's conversation (the AI's handling, an Agent's) goes over the item with the item's
    /// manager, and the Persona page and the tab stay as they were; elsewhere the handling one opens on the Persona page
    /// (#3114).
    @Test func aChainConversationIsPushedOverTheItemOnTheShell() {
        let model = AppModel()
        model.selectedTab = .chats
        model.openChat = nil
        let before = model.assistantCurrent
        let key = SessionKey(machineID: "box", sessionID: "h1")
        var pushed: [InboxChatRoute] = []
        InboxEventOpen.session(key, manager: true, owner: "m2", model: model) { pushed.append($0) }
        InboxEventOpen.session(key, manager: false, owner: nil, model: model) { pushed.append($0) }
        #expect(pushed == [InboxChatRoute(key: model.inHub(key), manager: "m2"), InboxChatRoute(key: model.inHub(key), manager: nil)])
        #expect(model.assistantCurrent == before && model.openChat == nil)
        #expect(model.selectedTab == .chats)
        InboxEventOpen.session(key, manager: true, owner: nil, model: model)
        #expect(model.assistantCurrent == model.inHub(key))
        #expect(model.selectedTab == .assistant)
    }

    @Test func aSuggestionsFirstLineAndButtons() throws {
        #expect(InboxEventText.firstLine("\n  第一行  \n第二行") == "第一行")
        let reply = InboxItem.Suggestion(version: 1, kind: "reply", text: "好")
        #expect(InboxEventText.actions(reply) == [.confirm("发送"), .edit, .reject])
        #expect(InboxEventText.actions(.init(version: 1, kind: "agent", text: "查")) == [.confirm("开始"), .edit, .reject])
        #expect(InboxEventText.actions(.init(version: 1, kind: "conclusion", text: "完")) == [.confirm("知道了"), .reject])
        let handback = InboxItem.Suggestion(version: 1, kind: "reply", text: "先问张三", handback: true)
        #expect(InboxEventText.actions(handback) == [.confirm("确认"), .edit, .reject])
        #expect(InboxEventText.kindTitle(handback) == "要你拿主意")
        // Only words make a suggestion to show.
        var it = try Self.item("{\(Self.base)}")
        it.suggestion = .init(version: 1, kind: "reply", text: "  ")
        #expect(it.currentSuggestion == nil)
    }

    @Test func whatTheManagerFiledSaysSo() throws {
        let filed = try Self.item("""
        {\(Self.base),"done_at":"2026-11-05T10:00:00Z","done_by":"manager","chain":[
          {"id":"c1","kind":"done","text":"管理者看完，不用管"}]}
        """)
        #expect(filed.isDone && InboxEventText.doneBy(filed) == "助手处理了")
        #expect(InboxEventText.symbol(filed.chain![0]) == Theme.Icon.done && InboxChainTarget.of(filed.chain![0]) == .nothing)
        let mine = try Self.item("{\(Self.base),\"done_at\":\"2026-11-05T10:00:00Z\",\"done_by\":\"user\"}")
        #expect(InboxEventText.doneBy(mine) == nil)
        // An FYI conclusion stays listed, with its card, until "got it".
        let fyi = try #require(try items()["lark:oc_demo7:700"])
        #expect(!fyi.isDone && fyi.triage == .fyi && fyi.currentSuggestion?.kind == "conclusion")
    }

    // MARK: Chain links

    @Test func chainEntriesGoWhereTheirLinksSay() throws {
        let all = try items()
        let chat = try #require(all["lark:oc_demo3:300"]?.chain)
        #expect(InboxChainTarget.of(chat[0]) == .source(position: "300", uid: nil))
        #expect(InboxChainTarget.of(chat[1]) == .inline) // triage: the reason in place
        #expect(InboxChainTarget.of(chat[2]) == .session(SessionKey(machineID: "m1", sessionID: "s-demo3"), manager: true))
        #expect(InboxChainTarget.of(chat[3]) == .inline) // you confirmed: the words
        let mail = try #require(all["mail:a1:ci:77"]?.chain)
        #expect(InboxChainTarget.of(mail[0]) == .source(position: nil, uid: 77))
        #expect(InboxChainTarget.of(mail[3]) == .session(SessionKey(machineID: "m1", sessionID: "s-demo4"), manager: false))

        let plain = InboxItem.ChainEntry(id: "s", kind: "sent", text: "发了", link: .init(type: "source"))
        #expect(InboxChainTarget.of(plain) == .source(position: nil, uid: nil))
        #expect(InboxChainTarget.of(plain, sourceShown: true) == .nothing) // the Mac shows the source beside it
        let web = InboxItem.ChainEntry(id: "w", kind: "sent", text: "评论了", link: .init(type: "source", url: "https://example.com/pr/1"))
        #expect(InboxChainTarget.of(web) == .url(URL(string: "https://example.com/pr/1")!))
        let other = InboxItem.ChainEntry(id: "i", kind: "related", text: "评审材料", link: .init(type: "item", id: "mail:a1:review:55"))
        #expect(InboxChainTarget.of(other) == .item("mail:a1:review:55"))
        #expect(InboxChainTarget.of(.init(id: "n", kind: "rejected", text: "你驳回了")) == .nothing)
        #expect(InboxChainTarget.inline.navigates == false && InboxChainTarget.item("x").navigates)
    }

    // MARK: The suggestion's buttons

    private static let path = "/api/v1/inbox/lark:oc_demo1:100/suggestion"
    nonisolated static let answered = """
    {"id":"lark:oc_demo1:100","source":"lark","kind":"dm","account":"feishu","account_name":"飞书","title":"张三","preview":"p","count":3,
     "status":"working","handling":{"state":"waiting"},"chain":[{"id":"c9","kind":"sent","text":"发了飞书消息"}]}
    """
    nonisolated static let staleBody = """
    {"code":"suggestion_stale","error":"建议已更新","item":{"id":"lark:oc_demo1:100","source":"lark","kind":"dm","account":"feishu",
     "account_name":"飞书","title":"张三","preview":"p","count":3,"status":"action","suggestion":{"version":3,"kind":"reply","text":"新的建议"}}}
    """

    private final class Applied { var items: [InboxItem] = [] }

    private func model(_ hub: FakeHub, _ applied: Applied) -> InboxSuggestionModel {
        let client = hub.client
        return InboxSuggestionModel(itemID: "lark:oc_demo1:100", send: { id, body in try await client.inboxSuggestion(id, body) },
                                    apply: { applied.items.append($0) })
    }

    private func body(_ r: LocalRequest) throws -> [String: JSONValue] {
        guard case .object(let o) = try JSON.decoder.decode(JSONValue.self, from: try #require(r.body)) else { return [:] }
        return o
    }

    @Test func confirmingSendsTheVersionShown() async throws {
        let hub = FakeHub(), applied = Applied()
        hub.on("POST", Self.path, json: Self.answered)
        let m = model(hub, applied)
        let s = InboxItem.Suggestion(version: 2, kind: "reply", text: "可以，我周四下班前把报价发你。")
        let outcome = await m.confirm(s)
        guard case .done(let item)? = outcome else { Issue.record("not done: \(String(describing: outcome))"); return }
        #expect(item.triage == .working && item.handling?.state == "waiting")
        #expect(applied.items.map(\.id) == ["lark:oc_demo1:100"])
        let sent = try body(try #require(hub.sent("POST", Self.path).first))
        #expect(sent["version"] == .number(2) && sent["action"] == .string("confirm"))
        #expect(sent["text"] == nil) // unchanged words: run as shown
        let clientID = sent["client_id"]?.string ?? ""
        #expect(UUID(uuidString: clientID) != nil)
        #expect(m.busy == nil && m.notice == nil && m.error == nil)
    }

    @Test func changedWordsGoWithTheConfirmation() async throws {
        let hub = FakeHub(), applied = Applied()
        hub.on("POST", Self.path, json: Self.answered)
        let m = model(hub, applied)
        let s = InboxItem.Suggestion(version: 2, kind: "reply", text: "可以")
        _ = await m.confirm(s, text: "  可以，周三给你  ")
        let sent = try body(try #require(hub.sent("POST", Self.path).first))
        #expect(sent["text"] == .string("可以，周三给你"))
    }

    @Test func aStaleSuggestionIsNotRunAndTheNewOneShows() async throws {
        let hub = FakeHub(), applied = Applied()
        hub.on("POST", Self.path) { _ in
            throw APIError(status: 409, message: "建议已更新", fields: ["code": "suggestion_stale"],
                           details: try JSON.decoder.decode(JSONValue.self, from: Data(Self.staleBody.utf8)))
        }
        let m = model(hub, applied)
        let outcome = await m.confirm(.init(version: 2, kind: "reply", text: "旧的"))
        guard case .stale(let item)? = outcome else { Issue.record("not stale: \(String(describing: outcome))"); return }
        #expect(item?.suggestion?.version == 3 && item?.suggestion?.text == "新的建议")
        #expect(applied.items.first?.suggestion?.version == 3) // redrawn with the hub's item
        #expect(m.notice == "建议已更新" && m.error == nil)
    }

    @Test func rejectingAndInstructing() async throws {
        let hub = FakeHub(), applied = Applied()
        hub.on("POST", Self.path, json: Self.answered)
        let m = model(hub, applied)
        let s = InboxItem.Suggestion(version: 4, kind: "reply", text: "好")
        let none = await m.instruct(s, "   ")
        #expect(none == nil && hub.sent("POST", Self.path).isEmpty) // no words, no request
        _ = await m.instruct(s, "别这么回，先问时间")
        _ = await m.reject(s)
        let sent = try hub.sent("POST", Self.path).map(body)
        #expect(sent.count == 2)
        #expect(sent[0]["action"] == .string("instruct") && sent[0]["text"] == .string("别这么回，先问时间") && sent[0]["version"] == .number(4))
        #expect(sent[1]["action"] == .string("reject") && sent[1]["text"] == nil)
    }

    @Test func aFailureKeepsTheSuggestion() async throws {
        let hub = FakeHub(), applied = Applied()
        hub.on("POST", Self.path) { _ in throw APIError(status: 502, message: "不确定发出去了没有", fields: ["code": "assistant_in_doubt"]) }
        let m = model(hub, applied)
        let outcome = await m.confirm(.init(version: 1, kind: "reply", text: "好"))
        #expect(outcome == .failed("不确定发出去了没有", nil))
        #expect(applied.items.isEmpty && m.error == "不确定发出去了没有")
    }

    // MARK: Non-409 embedded item backfill and localized error wording

    private static let keptHandoffItemJSON = #"""
    {"id":"lark:oc_demo1:100","source":"lark","kind":"dm","account":"feishu","account_name":"飞书","title":"张三","preview":"p","count":3,
     "status":"action","suggestion":{"version":2,"kind":"handoff","text":"转交给目标会话","machine_id":"m1","conversation":{"machine_id":"m1","session_id":"conv-1"}}}
    """#

    private static let clearedHandoffItemJSON = #"""
    {"id":"lark:oc_demo1:100","source":"lark","kind":"dm","account":"feishu","account_name":"飞书","title":"张三","preview":"p","count":3,
     "status":"action","handling":{"state":"failed","error":"转交结果不确定"}}
    """#

    private static func apiError(status: Int, json: String, requestID: String? = nil) throws -> APIError {
        let data = Data(json.utf8)
        return APIError(
            status: status,
            message: APIError.message(in: data) ?? "",
            fields: APIError.fields(in: data),
            requestID: requestID,
            details: try JSON.decoder.decode(JSONValue.self, from: data),
            rawBody: data
        )
    }

    @Test(arguments: ["busy", "conversation_busy"])
    func busyRefusalKeepsSuggestionAndAllowsImmediateRetry(code: String) async throws {
        let hub = FakeHub(), applied = Applied()
        let words = "目标会话正在忙，请稍后再试"
        let errJSON = #"{"code":"\#(code)","error":"\#(words)","delivered":"none","retryable":true,"item":\#(Self.keptHandoffItemJSON)}"#
        let err = try Self.apiError(status: 409, json: errJSON, requestID: "req-busy")
        var attempts = 0
        hub.on("POST", Self.path) { _ in
            attempts += 1
            if attempts == 1 { throw err }
            return Data(Self.answered.utf8)
        }
        let m = model(hub, applied)
        let suggestion = InboxItem.Suggestion(version: 2, kind: "handoff", text: "转交给目标会话", machineID: "m1")

        let first = await m.confirm(suggestion)
        guard case .failed(let message, let item)? = first else { Issue.record("expected failed: \(String(describing: first))"); return }
        #expect(message == words)
        #expect(item?.suggestion?.version == 2 && item?.currentSuggestion?.text == "转交给目标会话")
        #expect(applied.items.last?.currentSuggestion?.version == 2)
        #expect(m.error == words && m.notice == nil && m.busy == nil)
        #expect(InboxSuggestionEditor.closes(.failed(message, item)) == false)

        // Confirming again in place must not stay locked after a delivered:none refusal.
        let retry = await m.confirm(suggestion)
        guard case .done(let doneItem)? = retry else { Issue.record("expected retry to succeed: \(String(describing: retry))"); return }
        #expect(doneItem.triage == .working)
        #expect(m.error == nil && m.busy == nil && attempts == 2)
    }

    @Test func nodeUnreachableAndReconnectingDecodeEmbeddedItemWithLocalizedMessage() async throws {
        let cases: [(code: String, rawMessage: String, expectedLocalized: String, userMessage: String)] = [
            (
                "node_unreachable",
                "machine studio is offline",
                String(localized: "This computer is offline: Persona Link isn't running, or the computer is asleep."),
                "Studio 当前不在线，请唤醒电脑后再试。"
            ),
            (
                "node_reconnecting",
                "machine connection is reconnecting",
                String(localized: "The connection to this computer just dropped and is reconnecting, so this request wasn't sent. Wait a few seconds and try again."),
                "和 Studio 的连接刚断开，正在重连，这次请求还没有发出。请稍等几秒再试。"
            ),
        ]
        let suggestion = InboxItem.Suggestion(version: 2, kind: "handoff", text: "转交给目标会话", machineID: "m1")

        for tc in cases {
            // Without user_message: must decode embedded item and show localized business copy, never raw English.
            let noUMJSON = #"{"code":"\#(tc.code)","error":"\#(tc.rawMessage)","delivered":"none","retryable":true,"item":\#(Self.keptHandoffItemJSON)}"#
            let noUMErr = try Self.apiError(status: 503, json: noUMJSON, requestID: "req-503")
            let hub = FakeHub(), applied = Applied()
            var attempts = 0
            hub.on("POST", Self.path) { _ in
                attempts += 1
                if attempts == 1 { throw noUMErr }
                return Data(Self.answered.utf8)
            }
            let m = model(hub, applied)
            let outcome = await m.confirm(suggestion)
            guard case .failed(let message, let item)? = outcome else { Issue.record("expected failed for \(tc.code)"); continue }
            #expect(item?.currentSuggestion?.version == 2)
            #expect(applied.items.last?.currentSuggestion?.version == 2)
            #expect(message.hasPrefix(tc.expectedLocalized), "\(tc.code) got: \(message)")
            #expect(!message.contains(tc.rawMessage), "\(tc.code) leaked raw English: \(message)")
            #expect(m.error == message && m.busy == nil)
            #expect(InboxSuggestionEditor.closes(.failed(message, item)) == false)

            // Retry immediately after transient 503 delivered:none succeeds.
            guard case .done? = await m.confirm(suggestion) else { Issue.record("retry blocked after \(tc.code)"); continue }
            #expect(m.error == nil && attempts == 2)

            // With user_message: prefers computer-named localized user_message and still decodes embedded item.
            let withUMJSON = #"{"code":"\#(tc.code)","error":"\#(tc.rawMessage)","delivered":"none","retryable":true,"machine_name":"Studio","user_message":"\#(tc.userMessage)","item":\#(Self.keptHandoffItemJSON)}"#
            let withUMErr = try Self.apiError(status: 503, json: withUMJSON, requestID: "req-um")
            let withUMOutcome = InboxSuggestionOutcome.of(withUMErr)
            guard case .failed(let umText, let umItem) = withUMOutcome else { Issue.record("expected failed for \(tc.code) with user_message"); continue }
            #expect(umItem?.currentSuggestion?.version == 2)
            #expect(umText.hasPrefix(tc.userMessage), "\(tc.code) user_message got: \(umText)")
            #expect(umText.contains("503") && umText.contains("req-um"))
        }
    }

    @Test func inDoubtErrorDecodesClearedItemToRemoveOldSuggestionCard() async throws {
        let hub = FakeHub(), applied = Applied()
        let words = "无法确认是否送达，请检查结果后再发送。"
        let errJSON = #"{"code":"assistant_in_doubt","error":"\#(words)","delivered":"unknown","retryable":false,"item":\#(Self.clearedHandoffItemJSON)}"#
        let err = try Self.apiError(status: 502, json: errJSON, requestID: "req-502")
        hub.on("POST", Self.path) { _ in throw err }
        let m = model(hub, applied)
        let outcome = await m.confirm(.init(version: 2, kind: "handoff", text: "转交给目标会话", machineID: "m1"))
        guard case .failed(let message, let item)? = outcome else { Issue.record("expected failed: \(String(describing: outcome))"); return }
        #expect(message == words)
        let cleared = try #require(item)
        #expect(cleared.suggestion == nil && cleared.currentSuggestion == nil)
        #expect(cleared.handling?.state == "failed")
        #expect(applied.items.last?.currentSuggestion == nil)
        #expect(m.error == words && m.busy == nil)
        #expect(InboxSuggestionEditor.closes(.failed(message, item)) == true)

        let card = HandoffCardBody(version: 2, kind: "reply", text: "转交给目标会话", title: "张三", source: "lark")
        #expect(HandoffCardState.of(card, conversation: "conv-1", item: cleared, newest: true) == .replaced)
    }

    @Test func notFoundAndDeletedErrorsDecodeEmbeddedItem() async throws {
        for (status, code, words) in [
            (404, "not_found", "目标会话不存在"),
            (410, "conversation_deleted", "目标会话已被删除"),
        ] {
            let hub = FakeHub(), applied = Applied()
            let errJSON = #"{"code":"\#(code)","error":"\#(words)","delivered":"none","retryable":false,"item":\#(Self.clearedHandoffItemJSON)}"#
            let err = try Self.apiError(status: status, json: errJSON)
            hub.on("POST", Self.path) { _ in throw err }
            let m = model(hub, applied)
            let outcome = await m.confirm(.init(version: 2, kind: "handoff", text: "转交给目标会话"))
            guard case .failed(let message, let item)? = outcome else { Issue.record("expected failed for \(status)"); continue }
            #expect(message == words)
            #expect(item?.id == "lark:oc_demo1:100" && item?.currentSuggestion == nil)
            #expect(applied.items.last?.id == "lark:oc_demo1:100")
            #expect(m.error == words && m.busy == nil)
        }
    }

    @Test func emptyItemIDEmptyMessageAndInternal5xxFallBackSafely() throws {
        // An embedded item with an empty or whitespace-only id must be ignored rather than corrupting the store.
        for badID in ["", "   "] {
            let badIDJSON = #"{"code":"not_found","error":"missing","item":{"id":"\#(badID)","source":"lark","kind":"dm","account":"feishu","account_name":"飞书","title":"t","preview":"p","count":1}}"#
            let badIDErr = try Self.apiError(status: 404, json: badIDJSON)
            #expect(InboxSuggestionOutcome.of(badIDErr) == .failed("missing", nil))
        }

        // Blank server message falls back to non-empty HTTP status text with request ID instead of empty or bare request suffix.
        let blankErr = APIError(status: 502, message: "   ", fields: ["code": "assistant_in_doubt"], requestID: "req-blank")
        guard case .failed(let blankWords, nil) = InboxSuggestionOutcome.of(blankErr) else { Issue.record("expected failed"); return }
        #expect(!blankWords.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
        #expect(blankWords.contains(HTTPURLResponse.localizedString(forStatusCode: 502)))
        #expect(blankWords.contains("req-blank"))

        // Non-HTTP status (< 100) with blank message falls back to a non-empty localized prompt.
        let zeroErr = APIError(status: 0, message: "   ")
        #expect(InboxSuggestionOutcome.of(zeroErr) == .failed(String(localized: "Try again later."), nil))

        // Blank requestID on a 5xx business error must not append an empty request suffix.
        let blankReqErr = APIError(
            status: 503,
            message: "machine studio is offline",
            fields: ["code": "node_unreachable", "delivered": "none"],
            requestID: "   "
        )
        let expectedOffline = String(localized: "This computer is offline: Persona Link isn't running, or the computer is asleep.")
        #expect(InboxSuggestionOutcome.of(blankReqErr) == .failed(expectedOffline, nil))

        // 5xx internal without user_message hides raw diagnostic exceptions behind the localized generic message.
        let internalErr = APIError(status: 502, message: "private internal panic", fields: ["code": "internal"], requestID: "req-int")
        guard case .failed(let internalWords, nil) = InboxSuggestionOutcome.of(internalErr) else { Issue.record("expected failed"); return }
        #expect(!internalWords.contains("private internal panic"))
        #expect(internalWords.contains("502") && internalWords.contains("req-int"))

        // user_message takes precedence over OutboundSenderError shortcut; without user_message the shortcut stays active.
        let customSenderUM = "Studio 上的发件人权限已变更，请重新选择。"
        let senderWithUM = APIError(
            status: 400,
            message: "selected_sender invalid",
            fields: ["code": "outbound_sender_changed", "user_message": customSenderUM]
        )
        #expect(InboxSuggestionOutcome.of(senderWithUM) == .failed(customSenderUM, nil))
        let senderWithoutUM = APIError(status: 400, message: "selected_sender invalid", fields: ["code": "outbound_sender_changed"])
        #expect(InboxSuggestionOutcome.of(senderWithoutUM) == .failed(String(localized: "Available senders changed. Choose an available sender and try again."), nil))
    }

    @Test func doneItemKeepsErrorVisibleAfterEditorCloses() async throws {
        let doneItemJSON = #"""
        {"id":"lark:oc_demo1:100","source":"lark","kind":"dm","account":"feishu","account_name":"飞书","title":"张三","preview":"p","count":3,
         "done_at":"2026-11-05T10:00:00Z","done_by":"user"}
        """#
        let words = "这条收件箱已处理"
        let errJSON = #"{"code":"inbox_item_done","error":"\#(words)","delivered":"none","retryable":false,"item":\#(doneItemJSON)}"#
        let err = try Self.apiError(status: 409, json: errJSON)
        let hub = FakeHub(), applied = Applied()
        hub.on("POST", Self.path) { _ in throw err }
        let m = model(hub, applied)

        let outcome = await m.confirm(.init(version: 2, kind: "handoff", text: "转交给目标会话"))
        guard case .failed(let message, let item)? = outcome else { Issue.record("expected failed"); return }
        let doneItem = try #require(item)
        #expect(message == words && doneItem.isDone)
        #expect(applied.items.last?.isDone == true && m.error == words)
        #expect(InboxSuggestionEditor.closes(.failed(message, doneItem)) == true)

        // Parent InboxEventBlocks keeps showing model.error when item.isDone hides both the card and the instruction row.
        #expect(InboxEventBlocks.fallbackBanner(for: doneItem, error: m.error, notice: nil) == .error(words))
        #expect(InboxEventBlocks.fallbackBanner(for: doneItem, error: m.error, notice: "建议已更新") == .error(words))
        #expect(InboxEventBlocks.fallbackBanner(for: doneItem, error: nil, notice: "建议已更新") == .notice("建议已更新"))

        // Open items without a suggestion show error in statusAndInstruction, so fallbackBanner never duplicates error.
        let openCleared = try JSON.decoder.decode(InboxItem.self, from: Data(Self.clearedHandoffItemJSON.utf8))
        #expect(InboxEventBlocks.fallbackBanner(for: openCleared, error: words, notice: nil) == nil)
        #expect(InboxEventBlocks.fallbackBanner(for: openCleared, error: words, notice: "建议已更新") == .notice("建议已更新"))

        // Open items with an active suggestion render both error and notice inside InboxSuggestionCard.
        let openWithSuggestion = try JSON.decoder.decode(InboxItem.self, from: Data(Self.keptHandoffItemJSON.utf8))
        #expect(InboxEventBlocks.fallbackBanner(for: openWithSuggestion, error: words, notice: "建议已更新") == nil)
    }

    @Test func mismatchedEmbeddedItemIsIgnoredAndDoesNotCloseEditor() async throws {
        let foreignDoneItemJSON = #"""
        {"id":"lark:oc_other:999","source":"lark","kind":"dm","account":"feishu","account_name":"飞书","title":"李四","preview":"p","count":1,
         "done_at":"2026-11-05T10:00:00Z","done_by":"user"}
        """#
        let words = "无法确认是否送达，请检查结果后再发送。"
        let doubtErr = try Self.apiError(
            status: 502,
            json: #"{"code":"assistant_in_doubt","error":"\#(words)","delivered":"unknown","retryable":false,"item":\#(foreignDoneItemJSON)}"#
        )
        let hub = FakeHub(), applied = Applied()
        hub.on("POST", Self.path) { _ in throw doubtErr }
        let m = model(hub, applied)

        let outcome = await m.confirm(.init(version: 2, kind: "handoff", text: "转交给目标会话"))
        #expect(outcome == .failed(words, nil))
        #expect(applied.items.isEmpty)
        #expect(m.error == words && m.busy == nil)
        #expect(InboxSuggestionEditor.closes(.failed(words, nil)) == false)

        // Same isolation on 409 suggestion_stale and 409 inbox_retry_stale.
        let staleErr = try Self.apiError(
            status: 409,
            json: #"{"code":"suggestion_stale","error":"建议已更新","item":\#(foreignDoneItemJSON)}"#
        )
        #expect(InboxSuggestionOutcome.of(staleErr, expectedItemID: "lark:oc_demo1:100") == .stale(nil))

        let retryStaleErr = try Self.apiError(
            status: 409,
            json: #"{"code":"inbox_retry_stale","error":"无需重试","item":\#(foreignDoneItemJSON)}"#
        )
        let retryModel = InboxSuggestionModel(
            itemID: "lark:oc_demo1:100",
            send: { _, _ in throw retryStaleErr },
            retry: { _ in throw retryStaleErr },
            apply: { applied.items.append($0) }
        )
        #expect(await retryModel.retry() == .stale(nil))
        #expect(applied.items.isEmpty && retryModel.notice == "无需重试")
    }
}
