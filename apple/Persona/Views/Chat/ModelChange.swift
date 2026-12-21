import SwiftUI

/// Where the visible replies' models change (#5055), projected after folded rounds are resolved and before work opens.
/// Only loaded lines participate: prepending an older page rebuilds the first newer exchange with its new predecessor.
/// An upstream refusal's fallback notice in an exchange whose divider names the same switch puts its reason on that
/// divider and leaves the chat, so the switch is said once (#24333, the web's `markModelChanges`); one with no such
/// divider is the switch's mark itself (`RefusalNotice` draws it), so the next reply on its model gets none.
struct ModelChanges {
    private struct Reply {
        let id: String
        let name: String
        let canonical: String

        static func normalized(_ raw: String?) -> String? {
            guard let raw else { return nil }
            let id = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            return id.isEmpty || id == "<synthetic>" ? nil : id
        }

        static func known(_ raw: String?) -> Bool { normalized(raw) != nil }

        init?(_ raw: String?) {
            guard let id = Self.normalized(raw) else { return nil }
            self.id = id
            name = replyModelName(id)
            canonical = bareModel(id).lowercased()
        }

        func equals(_ other: Self) -> Bool { canonical == other.canonical || name == other.name }
    }

    private struct Mark {
        let index: Int
        let before: Bool
        let id: String
        let from: Reply
        let to: Reply
        /// The refusal's reason when an upstream refusal's fallback names this switch.
        var reason: String?
        /// The folded refusal record itself so `markReplyModels` still sees fallback evidence after `mark`.
        var refusal: ModelRefusal?
    }

    static func mark(_ lines: [ChatLine]) -> [ChatLine] {
        var previous: Reply?
        var marks: [Mark] = []
        /// Refusal notices whose reason went onto their exchange's divider: left out of the chat.
        var onDivider: Set<Int> = []
        var start = 0
        var boundary: Int?
        var before = false

        /// The exchange's divider, when its reply's model differs from the previous visible reply's: its index in `marks`.
        func markChange(to current: Reply) -> Int? {
            guard let from = previous, !from.equals(current), let boundary else { return nil }
            #if canImport(PersonaAgentSwitch)
            if case .row(.user(let item)) = lines[boundary].content, EngineHandoffExtract.handoff(in: item.text) != nil {
                return nil
            }
            #endif
            marks.append(Mark(index: boundary, before: before, id: "mc-" + lines[boundary].id, from: from, to: current))
            return marks.count - 1
        }

        func finish(_ end: Int) {
            defer { start = end }
            guard end > start else { return }
            var latest: Item?
            var latestLine = -1
            var refusals: [(index: Int, refusal: ModelRefusal, to: Reply)] = []
            for index in start..<end {
                let line = lines[index]
                // Open or closed, quiet rounds and recaps are not visible replies. Everything in a work line,
                // including a fallback's later tool call, counts beside the final answer.
                if line.inFoldedRound { continue }
                switch line.content {
                case .supervision, .backgroundGroup, .backgroundFold, .backgroundFoldStatus, .recaps, .row(.recap): continue
                case .row(.notice(let item)):
                    if let r = item.modelRefusal, r.isFallback, let to = Reply(r.fallbackModel) {
                        refusals.append((index, r, to))
                    }
                    continue
                default: break
                }
                for item in ChatLines.lineItems(line) where item.role == "assistant" && Reply.known(item.model) {
                    if let current = latest {
                        if (item.seq, item.part) >= (current.seq, current.part) { latest = item; latestLine = index }
                    } else {
                        latest = item
                        latestLine = index
                    }
                }
            }
            var marked: Int?
            if let latest, let current = Reply(latest.model) {
                marked = markChange(to: current)
                previous = current
            }
            for refused in refusals {
                if let m = marked, marks[m].reason == nil, marks[m].to.equals(refused.to) {
                    marks[m].reason = ModelFallbackText.reason(refused.refusal)
                    marks[m].refusal = refused.refusal
                    onDivider.insert(refused.index)
                } else if refused.index > latestLine {
                    // The notice draws the switch itself: the next reply on its model is no change.
                    previous = refused.to
                }
            }
        }

        for index in lines.indices {
            let line = lines[index]
            if line.inFoldedRound { continue }
            var opening = false
            if case .row(.user) = line.content { opening = true }
            if opening || line.startsExchange {
                finish(index)
                boundary = index
                if opening {
                    before = false
                } else {
                    switch line.content {
                    case .userImages, .row(.notice): before = false // photos / a visible wake, then the divider
                    default: before = true // a wake with no visible notice: before its first work or reply
                    }
                }
            }
        }
        finish(lines.count)
        guard !marks.isEmpty else { return lines }

        var out: [ChatLine] = []
        out.reserveCapacity(lines.count + marks.count)
        var next = marks.makeIterator()
        var mark = next.next()
        for (index, line) in lines.enumerated() {
            if let change = mark, change.before, change.index == index {
                out.append(.modelChange(id: change.id, from: change.from.id, to: change.to.id,
                                        reason: change.reason, refusalFallback: change.refusal))
                mark = next.next()
            }
            if !onDivider.contains(index) { out.append(line) }
            if let change = mark, !change.before, change.index == index {
                out.append(.modelChange(id: change.id, from: change.from.id, to: change.to.id,
                                        reason: change.reason, refusalFallback: change.refusal))
                mark = next.next()
            }
        }
        return out
    }

    // MARK: Reply model projection (#26534, web `markReplyModels`)

    private struct ReplyEra {
        var pick: String? = nil
        var marked: Bool
        var agent: String?
    }

    private struct ReplyMark {
        let anchorIndex: Int
        let answered: String
        let switched: String?
        let era: Int
        var fallback: Bool
    }

    private static let engineSwitchToRegex = try! NSRegularExpression(
        pattern: #"<persona-context\b[^>]*\bkind="engine-switch"[^>]*\bto="([^"]+)""#,
        options: [.caseInsensitive]
    )

    /// Extracts the destination engine when a user message carries an engine-switch handoff block.
    private static func engineSwitchTarget(of line: ChatLine) -> String? {
        #if canImport(PersonaAgentSwitch)
        if case .engineSwitch(_, let handoff, _, _) = line.content {
            return handoff.to.rawValue
        }
        #endif
        guard case .row(.user(let item)) = line.content, let text = item.text, text.contains("engine-switch") else {
            return nil
        }
        #if canImport(PersonaAgentSwitch)
        if let handoff = EngineHandoffExtract.handoff(in: text) {
            return handoff.to.rawValue
        }
        #endif
        let range = NSRange(text.startIndex..., in: text)
        guard let m = engineSwitchToRegex.firstMatch(in: text, range: range),
              m.numberOfRanges > 1,
              let r = Range(m.range(at: 1), in: text) else { return nil }
        return String(text[r])
    }

    private static func isOrchestrated(_ agent: String?, _ pick: String?) -> Bool {
        agent == "agy" && ModelNames.isOrchestrator(pick)
    }

    /// Attaches a `ReplyModel` to each finished visible exchange's reply (or finished work line when there are no
    /// reply words), consumes `model_switch` notices so they never render as messages/notices, and marks mismatches
    /// against the picked model (`asked` or recorded switch), matching `web/src/lib/model-change.ts` `markReplyModels`.
    static func markReplyModels(
        _ lines: [ChatLine],
        asked: String? = nil,
        replyModelAgent: String? = nil,
        activeModelFallback: ModelRefusal? = nil,
        stale: Bool = false
    ) -> [ChatLine] {
        var out = lines
        var consumedSwitches: Set<Int> = []

        // Locate the latest engine-switch boundary so `replyModelAgent` only applies after it (matching Web).
        var latestEngineStart: Int? = nil
        for index in lines.indices where !lines[index].inFoldedRound {
            if engineSwitchTarget(of: lines[index]) != nil { latestEngineStart = index }
        }

        var agent: String? = latestEngineStart == nil ? replyModelAgent : nil
        var eras: [ReplyEra] = [ReplyEra(marked: false, agent: agent)]
        var marks: [ReplyMark] = []
        var pending: String? = nil
        var previous: String? = nil
        var fallbackTo: String? = nil
        var latestAnswered = false

        var start = 0

        func finishExchange(_ end: Int) {
            defer { start = end }
            guard end > start else { return }

            // Check if this exchange opened with an engine-switch handoff.
            for index in start..<end where !lines[index].inFoldedRound {
                if let target = engineSwitchTarget(of: lines[index]) {
                    agent = (index == latestEngineStart ? replyModelAgent : nil) ?? target
                    eras.append(ReplyEra(marked: false, agent: agent))
                    pending = nil
                    previous = nil
                    fallbackTo = nil
                    break
                }
            }

            var latestItem: Item?
            var answerAnchor: Int?
            var workAnchor: Int?
            var modelChangeIndex: Int?
            var exchangeIsLive = false
            var hasExchangeContent = false
            var refusals: [ModelRefusal] = []
            var innerSwitches: [String] = []

            for index in start..<end {
                let line = lines[index]
                if line.inFoldedRound { continue }
                switch line.content {
                case .supervision, .backgroundGroup, .backgroundFold, .backgroundFoldStatus, .recaps, .row(.recap):
                    continue
                case .modelChange:
                    modelChangeIndex = index
                    if let folded = line.refusalFallback, folded.isFallback, folded.fallbackModel != nil {
                        refusals.append(folded)
                    }
                    continue
                case .row(.notice(let item)):
                    if item.isModelSwitch {
                        pending = item.modelSwitch ?? ""
                        fallbackTo = nil
                        consumedSwitches.insert(index)
                        continue
                    }
                    if let r = item.modelRefusal, r.isFallback, r.fallbackModel != nil {
                        refusals.append(r)
                    }
                    continue
                case .row(.user), .userImages:
                    hasExchangeContent = true
                    continue
                case .row(.assistant):
                    hasExchangeContent = true
                    answerAnchor = index
                case .work(_, _, let live, _, _):
                    hasExchangeContent = true
                    if live { exchangeIsLive = true } else { workAnchor = index }
                case .apiError:
                    hasExchangeContent = true
                    continue
                default:
                    break
                }
                for item in ChatLines.lineItems(line) {
                    if item.isModelSwitch {
                        innerSwitches.append(item.modelSwitch ?? "")
                    } else if item.role == "assistant", Reply.known(item.model) {
                        if let current = latestItem {
                            if (item.seq, item.part) >= (current.seq, current.part) { latestItem = item }
                        } else {
                            latestItem = item
                        }
                    }
                }
            }

            guard hasExchangeContent || !refusals.isEmpty || !innerSwitches.isEmpty else { return }

            if hasExchangeContent {
                if !exchangeIsLive, let answered = latestItem?.model, Reply.known(answered),
                   let anchor = answerAnchor ?? workAnchor {
                    latestAnswered = true
                    var switched: String? = nil
                    if let p = pending {
                        switched = p.isEmpty ? nil : p
                        eras.append(ReplyEra(pick: switched, marked: true, agent: agent))
                        pending = nil
                        // A model_switch is drawn on the next reply ("Switched to …"), never as a divider across the chat.
                        if let mcIdx = modelChangeIndex, lines[mcIdx].refusalReason == nil {
                            consumedSwitches.insert(mcIdx)
                        }
                    } else if let prev = previous,
                              !ModelNames.same(prev, answered),
                              bareModel(prev).lowercased() != bareModel(answered).lowercased(),
                              !isOrchestrated(agent, eras.last?.pick) {
                        eras.append(ReplyEra(marked: false, agent: agent))
                    }
                    if let fb = fallbackTo, !ModelNames.same(fb, answered) { fallbackTo = nil }
                    marks.append(ReplyMark(anchorIndex: anchor, answered: answered, switched: switched,
                                           era: eras.count - 1, fallback: fallbackTo != nil))
                    previous = answered
                } else {
                    latestAnswered = false
                }
            }

            for refused in refusals {
                guard let to = refused.fallbackModel else { continue }
                if latestAnswered, let lastIdx = marks.indices.last, ModelNames.same(marks[lastIdx].answered, to) {
                    marks[lastIdx].fallback = true
                }
                if refused.scope == "session" { fallbackTo = to }
            }

            // A switch recorded inside an exchange's own work applies from the next exchange.
            for inner in innerSwitches {
                pending = inner
                fallbackTo = nil
            }
        }

        for index in lines.indices {
            let line = lines[index]
            if line.inFoldedRound { continue }
            if case .row(.notice(let item)) = line.content, item.isModelSwitch {
                finishExchange(index)
                pending = item.modelSwitch ?? ""
                fallbackTo = nil
                consumedSwitches.insert(index)
                start = index + 1
                continue
            }
            var opening = false
            if case .row(.user) = line.content { opening = true }
            if opening || line.startsExchange {
                finishExchange(index)
            }
        }
        finishExchange(lines.count)

        guard !marks.isEmpty || !consumedSwitches.isEmpty else { return lines }

        let normalizedAsked = asked?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty == false ? asked : nil
        let currentReply = latestAnswered && pending == nil
        let latestIdx = (currentReply && !stale) ? marks.indices.last : nil
        let currentFallback: ModelRefusal? = {
            guard let latestIdx, let fb = activeModelFallback, fb.isFallback,
                  let target = fb.fallbackModel, ModelNames.same(target, marks[latestIdx].answered) else { return nil }
            return fb
        }()
        let orchestratorAsk = isOrchestrated(agent, normalizedAsked) ? normalizedAsked : nil
        let fallbackAsk = isOrchestrated(agent, currentFallback?.originalModel) ? currentFallback?.originalModel : nil
        if currentReply, !eras[eras.count - 1].marked, orchestratorAsk == nil, fallbackAsk == nil {
            eras[eras.count - 1].pick = normalizedAsked
        }

        for (idx, m) in marks.enumerated() {
            let era = eras[m.era]
            let pick = era.pick ?? (!era.marked && idx == latestIdx ? (fallbackAsk ?? orchestratorAsk) : nil)
            let orchestrated = isOrchestrated(era.agent, pick)
            let switched = (m.switched != nil && !orchestrated) ? m.switched : nil
            let off = pick != nil && !ModelNames.same(pick, m.answered)
                && (!orchestrated || m.fallback || (idx == latestIdx && currentFallback != nil))
            out[m.anchorIndex].replyModel = ReplyModel(answered: m.answered, picked: pick, switched: switched, off: off)
        }

        if consumedSwitches.isEmpty { return out }
        return out.enumerated().compactMap { consumedSwitches.contains($0.offset) ? nil : $0.element }
    }
}

/// The web's model-change row in iOS tokens: two hairlines and a non-interactive, page-colored capsule. `reason`: the
/// switch was an upstream refusal's fallback, its reason after the models in the caution color ("Opus 5.5 → Opus 5 ·
/// ⚠ Refused", #24333). `names.from` empty: a refusal record that does not say which model it refused.
struct ModelChangeDivider: View {
    let names: (from: String, to: String)
    let rawFrom: String
    let rawTo: String
    var reason: String? = nil
    var identifier = "chat.modelChange"

    private var models: String { names.from.isEmpty ? names.to : names.from + " → " + names.to }

    /// One of the hairlines either side; the quiet refused line (`RefusalNotice`) draws the same.
    static var rule: some View {
        let beautiful = AppStyle.current.usesBeautifulUI
        return Rectangle().fill(beautiful ? Theme.cardStroke : Color(uiColor: .separator))
            .frame(height: beautiful ? Theme.Size.line : Theme.Size.hairline)
            .frame(minWidth: Theme.Space.l, maxWidth: .infinity)
    }

    @ViewBuilder private func chip(wrapped: Bool) -> some View {
        HStack(spacing: Theme.Space.sm) {
            ThemedIcon(Theme.Icon.switchAgents)
                .scaledFrame(width: Theme.Size.iconXS, height: Theme.Size.iconXS)
            if wrapped {
                Text(verbatim: models)
                    .multilineTextAlignment(.center)
                    .fixedSize(horizontal: false, vertical: true)
            } else {
                Text(verbatim: models).lineLimit(1).fixedSize()
            }
            if let reason {
                Text(verbatim: "·").fixedSize()
                ThemedIcon(Theme.Icon.error)
                    .scaledFrame(width: Theme.Size.iconXS, height: Theme.Size.iconXS)
                    .foregroundStyle(Theme.caution)
                Group {
                    if wrapped {
                        Text(reason).multilineTextAlignment(.center).fixedSize(horizontal: false, vertical: true)
                    } else {
                        Text(reason).lineLimit(1).fixedSize()
                    }
                }
                .foregroundStyle(Theme.cautionText)
            }
        }
        .font(Theme.Font.label)
        .foregroundStyle(.secondary)
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.xs)
        .background(Theme.pageBackground.opacity(Theme.Fade.dividerBackground), in: .capsule)
        .overlay(Capsule().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline))
    }

    var body: some View {
        ViewThatFits(in: .horizontal) {
            MeasuredOnce {
                HStack(spacing: Theme.Space.m) {
                    Self.rule
                    chip(wrapped: false)
                    Self.rule
                }
            }
            MeasuredOnce { chip(wrapped: true) }
        }
        .padding(.vertical, Theme.Space.s)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(spoken)
        .accessibilityIdentifier(identifier)
        .help(rawFrom.isEmpty ? rawTo : rawFrom + " → " + rawTo)
    }

    private var spoken: String {
        let said = names.from.isEmpty ? names.to : String(localized: "Model changed from \(names.from) to \(names.to)")
        return reason.map { said + " · " + $0 } ?? said
    }
}
