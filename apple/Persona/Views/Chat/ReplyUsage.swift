import SwiftUI
#if os(iOS)
import PersonaModuleAPI
import PersonaWire
#endif

extension EnvironmentValues {
    /// What each finished reply says under itself, keyed by that reply's item id. Empty until the page has heard from
    /// the catalog, and on every screen that is not this chat.
    @Entry var replyUsage: [String: ReplyUsageView] = [:]
    /// Finished reply item ids whose usage is waiting on model prices (#28697): quiet reply model labels hold off
    /// while pending so a priced reply never flashes a model label and then removes it.
    @Entry var replyUsagePending: Set<String> = []
}

/// The label under one finished reply, and the card a tap opens (#5470, the web's reply bar; one card for an Agent's turn
/// and a Persona reply, #22903): what it draws and its lines, which VoiceOver reads.
struct ReplyUsageView: Equatable {
    var label: String
    var detail: ReplyUsageDetail
    var lines: [String]
    var actionLabel: String
}

/// Under a finished exchange's last reply: Translate (#20662) with the menu beside it while a translation shows, then
/// the clock and the cost or the token count. A tap on the cost opens the web's card (`ReplyUsageCardView`). A reply the
/// hub says is already in the interface language has Translate in its long-press menu instead, and the button only
/// while a translation of it runs or shows (#21695).
struct ReplyUsageFooter: View {
    var item: Item
    @Environment(\.replyUsage) private var usage
    @Environment(\.replyAnswers) private var answers
    @Environment(\.replyTranslationGroup) private var group
    @Environment(\.rowMemoScope) private var memoScope
    @State private var open = false
    #if os(iOS)
    @Environment(\.messagePlacementHub) private var hub
    #endif

    var body: some View {
        #if os(iOS)
        let placement = hub?.uiPlacementProjection(in: MessageFooterPlacement.region.id)
        let showsTranslate = placement?.deviceVisibility(of: MessageFooterPlacement.translate.id) == nil
        let showsUsage = placement?.deviceVisibility(of: MessageFooterPlacement.turnUsage.id) == nil
        #else
        let showsTranslate = true
        let showsUsage = true
        #endif
        let view = usage[item.id]
        if let group, answers.contains(item.id), let text = item.text, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
           case let row = ReplyTranslations.shared.row(RowMemo.renderKey(memoScope, item)),
           (showsTranslate && ReplyLanguage.offersTranslation(item.textLang, target: ReplyTranslations.target)) || row.translating(text) {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                ReplyTranslationStatus(row: row, text: text)
                HStack(spacing: Theme.Space.sm) {
                    if showsTranslate { ReplyTranslationControl(row: row, text: text, group: group) }
                    if let view { usageLine(view, showsUsage: showsUsage) }
                }
                // Translate's 44 pt reach past the row, which is as tall as its icon.
                .padding(.vertical, -Theme.Space.sm)
            }
            .font(Theme.Font.caption)
            .foregroundStyle(Theme.Reply.secondaryInk)
            // 12 pt under the reply: at 4 pt a press on its last line went to Translate below it (#24011).
            .padding(.top, Theme.Space.m)
        } else if let view {
            usageLine(view, showsUsage: showsUsage)
                .font(Theme.Font.caption)
                .foregroundStyle(Theme.Reply.secondaryInk)
                .padding(.top, Theme.Space.m)
        }
    }

    private func usageLine(_ view: ReplyUsageView, showsUsage: Bool) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
            if let ts = item.ts, ts.isMeaningful {
                Text(ts.formatted(date: .omitted, time: .shortened))
                    .lineLimit(1)
            }
            if showsUsage {
                Button {
                    open = true
                } label: {
                    Text(view.label).buttonLabelLine()
                }
                .buttonStyle(.plain)
                .accessibilityHint(view.actionLabel)
            }
        }
        .accessibilityIdentifier("chat.reply-usage")
        .onAppear {
            #if DEBUG
            if ProcessInfo.processInfo.arguments.contains("-showReplyUsage") { open = true }
            #endif
        }
        .sheet(isPresented: $open) {
            ReplyUsageDetails(detail: view.detail, lines: view.lines)
        }
    }
}

/// Whether a reply gets Translate under it (#21695): unless the hub said it is already in the interface language
/// (`Item.textLang`, spec/fixtures/reply-language; zh-Hans and zh-Hant are one family, as the hub's translation treats
/// them). An older hub, or a reply the hub could not tell, keeps it: one that needs translating is never hidden.
nonisolated enum ReplyLanguage {
    static func offersTranslation(_ textLang: String?, target: String) -> Bool {
        guard let textLang, !textLang.isEmpty else { return true }
        return TranslationPrefs.family(textLang.lowercased()) != TranslationPrefs.family(target.lowercased())
    }
}

extension ReplyTranslationRow {
    /// A translation of `text` into the interface language is on this row, running or shown (Translate pressed).
    func translating(_ text: String) -> Bool {
        guard let entry, entry.target == ReplyTranslations.target, entry.text == text else { return false }
        return entry.shown
    }
}

extension ReplyTranslations {
    /// Translate in a reply's long-press menu (#21695): for a reply that has the footer but no button in it because the
    /// hub said it is already in the interface language, read from the reply row's environment as the bar opens
    /// (`MessageLongPress`). Nil for anything else, and while its translation already runs or shows.
    func menuAction(for bar: MessageBarInfo, in env: EnvironmentValues?, includesFooter: Bool = false) -> (() -> Void)? {
        guard let env else { return nil }
        return menuAction(for: bar, group: env.replyTranslationGroup, memoScope: env.rowMemoScope,
                          finished: env.replyAnswers.contains(bar.id), includesFooter: includesFooter)
    }

    func menuAction(for bar: MessageBarInfo, group: String?, memoScope: String, finished: Bool,
                    includesFooter: Bool) -> (() -> Void)? {
        guard !bar.isUser, !bar.pending, let item = bar.starItem, let group, finished,
              let text = item.text, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
        let key = RowMemo.renderKey(memoScope, item)
        if !includesFooter {
            guard !ReplyLanguage.offersTranslation(item.textLang, target: Self.target), !row(key).translating(text) else { return nil }
        }
        return { [weak self] in self?.toggle(row: key, text: text, group: group) }
    }
}

/// The card in a sheet a tap on the cost opens, as tall as the card (the owner, 2026-12-06: no empty half sheet under it).
/// Measured inside the scroll view, as `KBRemoveLinkSheet` does: a card taller than the screen (the largest text
/// sizes) gets the tallest sheet the system gives and scrolls; `.medium` only until it is measured.
struct ReplyUsageDetails: View {
    var detail: ReplyUsageDetail
    var lines: [String]
    @State private var height: CGFloat = 0

    var body: some View {
        ScrollView {
            ReplyUsageCardView(detail: detail, lines: lines)
                .padding(Theme.Space.page)
                .onGeometryChange(for: CGFloat.self, of: { $0.size.height.rounded(.up) }) { height = $0 }
        }
        .scrollBounceBehavior(.basedOnSize)
        .themedGroupedPage()
        .presentationDetents(height > 0 ? [.height(height)] : [.medium])
        .presentationDragIndicator(.visible)
    }
}

/// Asks the catalog once per model id and publishes the labels. The book is created once. Each task and each line
/// change stores the latest lines and the current group's client on `box` (a `View` body cannot assign them).
struct ReplyUsageLoader: ViewModifier {
    var items: [Item]
    var lines: [ChatLine]
    var persona: Bool
    var hideAnswerID: String?
    var canAsk: Bool
    /// The chat's hub group: its finished replies are translated there (#20662).
    var group: String
    var catalog: @MainActor ([String]) async throws -> [String: ModelPrice?]
    @State private var map: [String: ReplyUsageView] = [:]
    @State private var pending: Set<String> = []
    /// Each finished exchange's last reply: where Translate goes (the web's reply bar).
    @State private var answers: Set<String> = []
    @State private var box = ReplyUsageBox()
    /// The model ids the catalog task asks for. Empty until the transcript's cheap signature changes.
    @State private var idsKey = ""

    /// Item count and the last seq. Streaming an existing item does not sum the transcript again.
    private var itemKey: String { "\(items.count)#\(items.last?.seq ?? 0)#\(canAsk)" }

    func body(content: Content) -> some View {
        content
            .environment(\.replyUsage, map)
            .environment(\.replyUsagePending, pending)
            .environment(\.replyAnswers, answers)
            .environment(\.replyTranslationGroup, canAsk ? group : nil)
            .task(id: itemKey) {
                guard canAsk else { return }
                prepare()
                let exchanges = chatUsage(items)
                box.exchanges = exchanges
                publishAnswers()
                let key = ReplyUsageText.catalogIDs(exchanges).joined(separator: "\n")
                if key != idsKey { idsKey = key }
                map = ReplyUsageText.views(box)
                pending = ReplyUsageText.pendingIDs(box)
            }
            .task(id: canAsk ? idsKey : "") {
                guard canAsk, !idsKey.isEmpty else { return }
                prepare()
                box.book.onUpdate = {
                    map = ReplyUsageText.views(box)
                    pending = ReplyUsageText.pendingIDs(box)
                }
                box.book.request(idsKey.split(separator: "\n").map(String.init))
                do {
                    try await box.book.drain()
                } catch {
                    pending = ReplyUsageText.pendingIDs(box)
                    return
                }
                map = ReplyUsageText.views(box)
                pending = ReplyUsageText.pendingIDs(box)
            }
            .onChange(of: hideAnswerID) { _, _ in publish() }
            .onChange(of: persona) { _, _ in publish() }
    }

    /// The latest inputs, read when a price is asked and when the lines change. Not called from `body`.
    private func prepare() {
        box.group = group
        ReplyPriceBooks.use(group, ask: catalog)
        box.timings = ReplyUsageText.timings(lines)
        box.persona = persona
        box.hide = hideAnswerID
        box.durationText = ReplyUsageText.durationText
    }

    private func publish() {
        prepare()
        map = ReplyUsageText.views(box)
        pending = ReplyUsageText.pendingIDs(box)
        publishAnswers()
    }

    /// The exchanges' last replies, but not the one still being written.
    private func publishAnswers() {
        var next = Set(box.exchanges.compactMap(\.answerID))
        if let hideAnswerID { next.remove(hideAnswerID) }
        if next != answers { answers = next }
    }
}

/// The latest inputs the one price book reads. A trailing closure on `PriceBook` would bind to the clock.
private final class ReplyUsageBox {
    /// The chat's hub group, whose prices `book` holds.
    var group = ""
    var timings: [ReplyTiming] = []
    var persona = false
    var hide: String?
    var durationText = UsageDurationText.english
    var exchanges: [ExchangeUsage] = []
    var book: PriceBook { ReplyPriceBooks.book(group) }
}

/// Each hub group's catalog prices, shared by every chat that shows its replies' usage. A chat page's loader is made
/// again once or twice as its transcript arrives, its state with it; with a book of its own it cancelled the prices it
/// had just asked for and asked again (`POST /api/v1/launchers/catalog`, 18 cancelled in a quarter of an hour on a
/// phone, #36584). Shared, the page made again finds them answered or in flight, and the request runs in a task of its
/// own, which a page going away does not cancel.
enum ReplyPriceBooks {
    private static var books: [String: PriceBook] = [:]
    private static var asks: [String: @MainActor ([String]) async throws -> [String: ModelPrice?]] = [:]

    /// The group's book, made on first use.
    static func book(_ group: String) -> PriceBook {
        if let book = books[group] { return book }
        let book = PriceBook(ask: { ids in
            guard let ask = asks[group] else { throw CancellationError() }
            return try await Task { try await ask(ids) }.value
        })
        books[group] = book
        return book
    }

    /// How the group's prices are asked for now (the latest chat's `catalog`).
    static func use(_ group: String, ask: @escaping @MainActor ([String]) async throws -> [String: ModelPrice?]) {
        asks[group] = ask
    }
}

/// The label and the card, from the same strings the web uses.
enum ReplyUsageText {
    /// Hour-and-above words from the catalog. Under an hour the digits are the same in every language.
    static var durationText: UsageDurationText {
        UsageDurationText(
            hoursMinutes: { hours, minutes in String(localized: "\(hours)h \(minutes)m") },
            daysHoursMinutes: { days, hours, minutes in String(localized: "\(days)d \(hours)h \(minutes)m") }
        )
    }

    static func timings(_ lines: [ChatLine]) -> [ReplyTiming] {
        lines.map { line in
            switch line.content {
            case .row(.user): ReplyTiming(isUser: true)
            case .row(.assistant(let item)): ReplyTiming(replyID: item.id)
            case .answerPart(let item, _, let index, let count) where index == count - 1: ReplyTiming(replyID: item.id)
            case .work(_, _, let live, let start, let end): ReplyTiming(live: live, workStart: start, workEnd: end)
            default: ReplyTiming()
            }
        }
    }

    static func catalogIDs(_ exchanges: [ExchangeUsage]) -> [String] {
        var ids: [String] = []
        var seen: Set<String> = []
        for ex in exchanges {
            for id in summarize(ex.usage).map(catalogIds) ?? [] where seen.insert(id).inserted { ids.append(id) }
        }
        return ids
    }

    fileprivate static func pendingIDs(_ box: ReplyUsageBox) -> Set<String> {
        var out: Set<String> = []
        for ex in box.exchanges {
            guard let summary = summarize(ex.usage), let answer = ex.answerID, answer != box.hide else { continue }
            let ids = catalogIds(summary)
            if !ids.isEmpty, !box.book.ready(ids) { out.insert(answer) }
        }
        return out
    }

    fileprivate static func views(_ box: ReplyUsageBox) -> [String: ReplyUsageView] {
        let durations = replyUsageMillis(box.timings)
        var out: [String: ReplyUsageView] = [:]
        for ex in box.exchanges {
            guard let summary = summarize(ex.usage), let answer = ex.answerID, answer != box.hide else { continue }
            let ids = catalogIds(summary)
            if !ids.isEmpty, !box.book.ready(ids) { continue }
            let cost = ids.isEmpty ? nil : turnCost(summary.models) { box.book.priceOf($0) }
            guard let label = replyLabel(persona: box.persona, usage: summary, cost: cost) else { continue }
            // One card in both chats (#22903): a Persona reply's value is an estimate at list prices, and says so.
            let card = usageCard(summary, cost: cost, ms: durations[answer], text: box.durationText)
            let detail = ReplyUsageDetail.make(summary, card: card, cost: cost, estimate: box.persona)
            out[answer] = ReplyUsageView(label: labelText(label), detail: detail, lines: lines(card, estimate: box.persona, tokens: detail.tokens != nil),
                                         actionLabel: String(localized: "Request details"))
        }
        return out
    }

    private static func labelText(_ label: ReplyLabel) -> String {
        switch label.kind {
        case .worth: String(localized: "Worth \(label.amount)")
        case .tokens: String(localized: "\(label.amount) tokens")
        case .approx: String(localized: "≈ \(label.amount)")
        }
    }

    /// The card's lines, in the web's order (`usageLines`): what VoiceOver reads. A Persona reply's value is an estimate
    /// (`estimate`); without `tokens` (the exchange reported none) there is no token or cache line.
    static func lines(_ card: ReplyUsageCard, estimate: Bool, tokens: Bool) -> [String] {
        var lines: [String] = []
        if let cost = card.cost {
            lines.append(String(localized: "Request details"))
            lines.append(estimate ? String(localized: "About \(cost) for this reply, estimated at list prices")
                                  : String(localized: "Token value this turn: \(cost)"))
        }
        if !card.modelCosts.isEmpty {
            lines.append(String(localized: "By model:"))
            for (name, share) in card.modelCosts { lines.append(String(localized: "· \(name) \(share)")) }
        }
        if tokens {
            lines.append(String(localized: "Tokens: \(card.total) total · input \(card.input) · output \(card.output)"))
            if let rate = card.rate {
                lines.append(String(localized: "Cache breakdown: read \(card.cacheRead) · write \(card.cacheWrite) · hit rate \(rate)"))
            } else {
                lines.append(String(localized: "Cache breakdown: read \(card.cacheRead) · write \(card.cacheWrite)"))
            }
        }
        if let duration = card.duration { lines.append(String(localized: "Time \(duration)")) }
        if let name = card.singleModel { lines.append(String(localized: "Model: \(name)")) }
        else if card.modelCount > 1 { lines.append(String(localized: "Model: \(card.modelCount) models")) }
        if card.lowCache {
            lines.append(String(localized: "Suggestion: \(String(localized: "Cache hit rate is low; more context was billed again this turn"))"))
        }
        if card.cost == nil { lines.append(String(localized: "Cost unavailable for this turn; showing usage only")) }
        return lines
    }
}
