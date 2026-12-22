import PersonaWire
import SwiftUI
#if canImport(UIKit)
import UIKit
#endif

/// Native iOS To Verify (`user_check`) card shown inside the Assistant bottom action tray and task board (#23511):
/// leads with a concise conclusion summary, renders structured deliverables (screenshots + PR/deploy/doc links),
/// keeps criteria folded under a single disclosure line, and aligns Open, Return, and Pass in the footer with an
/// inline optional-reason Return composer.
struct ToVerifyCardView: View {
    var todo: TodoItem
    var ask: TodoAsk? = nil
    var group: String
    var open: (() -> Void)? = nil
    /// False where the tray's folded row header above already displays the task title.
    var showsTitle = true
    var actions: BriefActions = .shared
    var returns: ToVerifyReturnActions = .shared

    @Environment(AppModel.self) private var model
    @Environment(\.openLink) private var openLink
    @State private var criteriaExpanded = false
    @State private var openedDetails: OpenedDetails?
    @State private var openedImage: OpenedImage?
    @FocusState private var reasonFocused: Bool

    private struct OpenedImage: Identifiable {
        let items: [ViewerImage]
        let index: Int
        let id = UUID()
    }

    private enum OpenedDetails: Identifiable {
        case link(LinkTarget)
        case file(FileRef)

        var id: String {
            switch self {
            case .link(let target): "link:" + target.id
            case .file(let ref): "file:" + ref.id
            }
        }
    }

    private var roundKey: String {
        ToVerifyReturnActions.key(todoID: todo.id, round: ask?.askedAt, group: group)
    }

    private var briefRow: BriefBody.Row? { ask?.row(for: todo) }

    private var passOutcome: BriefActions.Outcome? {
        actions.outcome(accepting: todo.id, askedAt: ask?.askedAt, group: group)
    }

    private var returnOutcome: ToVerifyReturnActions.Outcome? {
        returns.outcome(roundKey)
    }

    private var isPassBusy: Bool { passOutcome == .busy }
    private var isReturnBusy: Bool { returns.isBusy(roundKey) }
    private var isAnyBusy: Bool { isPassBusy || isReturnBusy }
    private var isAwaitingRecheck: Bool {
        actions.isAwaitingRecheck(accepting: todo.id, askedAt: ask?.askedAt, group: group,
                                  supervisionUpdatedAt: todo.supervision?.updatedAt)
    }
    private var isRecheckWaiting: Bool {
        todo.supervision?.acceptanceRecheck != nil || isAwaitingRecheck
    }
    private var passInlineError: String? {
        actions.inlineError(accepting: todo.id, askedAt: ask?.askedAt, group: group)
    }

    private var isPassSettled: Bool {
        switch passOutcome {
        case .completed?, .taken?, .alreadyHandled?, .hubTooOld?: true
        case .marked?, .busy?, nil: false
        }
    }

    private var isReturnSettled: Bool {
        returnOutcome?.isSettled == true
    }

    var body: some View {
        cardContent
            .background {
                Color.clear.sheet(item: $openedDetails) { detail in
                    switch detail {
                    case .link(let target): LinkSheet(target: target, key: model.assistantMain ?? model.assistantCurrent)
                    case .file(let ref): FileViewer(ref: ref)
                    }
                }
            }
            .fullScreenCover(item: $openedImage) { chosen in
                ImageViewer(items: chosen.items, index: chosen.index)
            }
    }

    @ViewBuilder private var cardContent: some View {
        let card = ToVerifyPresentation.project(
            todo: todo,
            ask: ask,
            row: briefRow,
            group: group,
            features: model.features(group)
        )
        if passOutcome != .completed {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                if showsTitle {
                    Text(todo.title)
                        .font(Theme.Font.secondaryStrong)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if let summary = card.summary, !summary.isEmpty {
                    Text(summary)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(card.isBoilerplateSummary ? .secondary : .primary)
                        .lineLimit(3)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityIdentifier("to-verify.summary.\(todo.id)")
                }
                if !card.deliverables.isEmpty {
                    deliverablesSection(card.deliverables)
                }
                if let criteria = card.criteria {
                    criteriaFold(criteria)
                }
                if let meta = waitMeta(card) {
                    Text(meta)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .accessibilityIdentifier("to-verify.meta.\(todo.id)")
                }
                if card.forBriefing {
                    BriefHeldMark(id: todo.id)
                }
                if isRecheckWaiting {
                    AcceptanceRecheckBanner(recheck: card.acceptanceRecheck, todoID: todo.id)
                }
                if let errorMessage = passInlineError, !isRecheckWaiting {
                    InlineAcceptanceErrorBanner(message: errorMessage, todoID: todo.id) {
                        actions.clearInlineError(accepting: todo.id, askedAt: ask?.askedAt, group: group)
                    }
                }
                footer(card)
                if let route = card.returnRoute, returns.isOpen(roundKey), !isPassSettled, !isReturnSettled {
                    returnComposer(route: route)
                }
                if let suggestion = ask?.suggestion {
                    RuleSuggestionLine(suggestion: suggestion, card: .todo(todo.id, round: ask?.askedAt ?? ""), group: group)
                }
            }
            .padding(.vertical, Theme.Space.xs)
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("to-verify.card.\(todo.id)")
        }
    }

    // MARK: - Deliverables

    @ViewBuilder
    private func deliverablesSection(_ deliverables: ToVerifyPresentation.Deliverables) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if !deliverables.images.isEmpty {
                ScrollView(.horizontal, showsIndicators: false) {
                    HStack(spacing: Theme.Space.s) {
                        ForEach(Array(deliverables.images.enumerated()), id: \.element.id) { index, image in
                            ToVerifyImageThumb(image: image) {
                                openedImage = OpenedImage(items: Self.viewerItems(for: deliverables.images), index: index)
                            }
                        }
                    }
                }
                .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
                .accessibilityIdentifier("to-verify.images.\(todo.id)")
            }
            if !deliverables.links.isEmpty || !deliverables.files.isEmpty {
                FlowLayoutRow(spacing: Theme.Space.xs) {
                    ForEach(deliverables.links) { item in
                        Button {
                            Haptics.tap()
                            if let openLink { openLink(item.url) }
                            else { openedDetails = .link(LinkTarget(url: item.url)) }
                        } label: {
                            HStack(spacing: Theme.Space.xs) {
                                ThemedIcon(Self.linkIcon(item.kind))
                                    .font(Theme.Font.labelStrong)
                                    .foregroundStyle(Theme.accent)
                                Text(item.label)
                                    .font(Theme.Font.captionMedium)
                                    .foregroundStyle(.primary)
                                    .lineLimit(1)
                                if let badge = item.badge {
                                    Text(badge)
                                        .font(Theme.Font.labelStrong)
                                        .foregroundStyle(Self.badgeColor(item.tone))
                                        .lineLimit(1)
                                }
                            }
                            .padding(.horizontal, Theme.Space.s)
                            .padding(.vertical, Theme.Space.xs)
                            .background(Theme.Fill.chip, in: .capsule)
                        }
                        .buttonStyle(.plain)
                        .accessibilityIdentifier("to-verify.link.\(item.id)")
                    }
                    ForEach(deliverables.files) { file in
                        Button {
                            Haptics.tap()
                            openedDetails = .file(file.ref)
                        } label: {
                            HStack(spacing: Theme.Space.xs) {
                                ThemedIcon(Theme.Icon.file)
                                    .font(Theme.Font.labelStrong)
                                    .foregroundStyle(Theme.accent)
                                Text(file.label)
                                    .font(Theme.Font.captionMedium)
                                    .foregroundStyle(.primary)
                                    .lineLimit(1)
                            }
                            .padding(.horizontal, Theme.Space.s)
                            .padding(.vertical, Theme.Space.xs)
                            .background(Theme.Fill.chip, in: .capsule)
                        }
                        .buttonStyle(.plain)
                        .accessibilityIdentifier("to-verify.file.\(file.id)")
                    }
                }
                .accessibilityIdentifier("to-verify.deliverables.\(todo.id)")
            }
        }
    }

    // MARK: - Folded Criteria Checklist

    @ViewBuilder
    private func criteriaFold(_ criteria: ToVerifyPresentation.CriteriaSummary) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Button {
                Haptics.tap()
                withAnimation(Theme.Motion.state) { criteriaExpanded.toggle() }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    DisclosureChevron(open: criteriaExpanded)
                        .font(Theme.Font.labelStrong)
                        .foregroundStyle(.tertiary)
                    Text(String(localized: "Criteria checklist · \(criteria.metCount)/\(criteria.totalCount) met [To Verify]"))
                        .font(Theme.Font.captionMedium)
                        .foregroundStyle(.secondary)
                        .monospacedDigit()
                        .lineLimit(1)
                }
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityValue(criteriaExpanded ? String(localized: "Expanded") : String(localized: "Collapsed"))
            .accessibilityIdentifier("to-verify.criteria.toggle.\(todo.id)")

            if criteriaExpanded {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    ForEach(criteria.items, id: \.criterion) { item in
                        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                            ThemedIcon(Self.criterionSymbol(item.mark))
                                .font(Theme.Font.labelStrong)
                                .foregroundStyle(Self.criterionColor(item.mark))
                                .scaledFrame(width: Theme.Size.markM)
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text(item.criterion)
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(.primary)
                                    .fixedSize(horizontal: false, vertical: true)
                                if let evidence = item.evidence {
                                    Text(evidence)
                                        .font(Theme.Font.label)
                                        .foregroundStyle(.secondary)
                                        .lineLimit(2)
                                        .fixedSize(horizontal: false, vertical: true)
                                }
                            }
                        }
                    }
                }
                .padding(.leading, Theme.Space.m)
                .accessibilityIdentifier("to-verify.criteria.list.\(todo.id)")
            }
        }
    }

    // MARK: - Action Footer

    @ViewBuilder
    private func footer(_ card: ToVerifyPresentation.Card) -> some View {
        if let outcomeText = settledOutcomeText {
            Text(outcomeText)
                .font(Theme.Font.captionMedium)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("brief.outcome.\(todo.id)")
        } else {
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Theme.Space.s) {
                    openButton
                    if let route = card.returnRoute {
                        returnToggleButton(route: route)
                    }
                    passButton
                }
                .fixedSize(horizontal: true, vertical: false)
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    HStack(spacing: Theme.Space.s) {
                        openButton
                        if let route = card.returnRoute {
                            returnToggleButton(route: route)
                        }
                    }
                    passButton.frame(maxWidth: .infinity)
                }
            }
            .frame(maxWidth: .infinity, alignment: .trailing)
            .padding(.top, Theme.Space.xxs)
        }
    }

    private var openButton: some View {
        Button {
            if let open { open() } else { TasksStore.shared.detailTask = todo.id }
        } label: {
            Text("Open").lineLimit(1).buttonLabelHeight()
        }
        .font(Theme.Font.captionStrong)
        .themedButton()
        .accessibilityLabel(String(localized: "Open: \(todo.title)"))
        .accessibilityIdentifier("to-verify.open.\(todo.id)")
    }

    private func returnToggleButton(route: ToVerifyPresentation.ReturnRoute) -> some View {
        _ = route
        let composerOpen = returns.isOpen(roundKey)
        return Button {
            Haptics.tap()
            withAnimation(Theme.Motion.state) {
                if composerOpen {
                    reasonFocused = false
                    returns.cancel(roundKey)
                } else {
                    returns.open(roundKey)
                    reasonFocused = true
                }
            }
        } label: {
            Text("Return [To Verify]").lineLimit(1).buttonLabelHeight()
        }
        .font(Theme.Font.captionStrong)
        .themedButton()
        .disabled(isAnyBusy)
        .accessibilityLabel(String(localized: "Return: \(todo.title) [To Verify]"))
        .accessibilityIdentifier("to-verify.return.\(todo.id)")
    }

    private var passButton: some View {
        Button {
            Haptics.tap()
            Task {
                if let row = briefRow, row.askedAt?.isEmpty == false {
                    await actions.accept(row, group: group, inlineError: true, supervisionUpdatedAt: todo.supervision?.updatedAt)
                } else {
                    await actions.passDirectly(todoID: todo.id, group: group, inlineError: true, supervisionUpdatedAt: todo.supervision?.updatedAt)
                }
            }
        } label: {
            Text("Pass [To Verify]")
                .lineLimit(1)
                .opacity(isPassBusy ? 0 : 1)
                .buttonLabelHeight()
                .frame(maxWidth: .infinity)
                .overlay { if isPassBusy { ProgressView().controlSize(.small) } }
        }
        .font(Theme.Font.captionStrong)
        .themedButton(prominent: true)
        .disabled(isAnyBusy || isRecheckWaiting)
        .accessibilityLabel(String(localized: "Pass: \(todo.title) [To Verify]"))
        .accessibilityIdentifier("brief.accept.\(todo.id)")
    }

    // MARK: - Inline Return Composer

    @ViewBuilder
    private func returnComposer(route: ToVerifyPresentation.ReturnRoute) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            TextField(
                String(localized: "Optional feedback for rework… [To Verify]"),
                text: Binding(
                    get: { returns.draft(roundKey) },
                    set: { returns.setDraft($0, for: roundKey) }
                ),
                axis: .vertical
            )
            .font(Theme.Font.secondary)
            .lineLimit(1...3)
            .focused($reasonFocused)
            .disabled(isAnyBusy)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            .accessibilityLabel(String(localized: "Feedback for returning \(todo.title) [To Verify]"))
            .accessibilityIdentifier("to-verify.return.field.\(todo.id)")

            HStack(spacing: Theme.Space.s) {
                Spacer(minLength: 0)
                Button {
                    reasonFocused = false
                    withAnimation(Theme.Motion.state) { returns.cancel(roundKey) }
                } label: {
                    Text("Cancel").lineLimit(1).buttonLabelHeight()
                }
                .font(Theme.Font.captionStrong)
                .themedButton()
                .disabled(isReturnBusy)
                .accessibilityIdentifier("to-verify.return.cancel.\(todo.id)")

                Button {
                    reasonFocused = false
                    Task {
                        await returns.submit(key: roundKey, todoID: todo.id, group: group, route: route)
                    }
                } label: {
                    Text("Send Return [To Verify]")
                        .lineLimit(1)
                        .opacity(isReturnBusy ? 0 : 1)
                        .buttonLabelHeight()
                        .overlay { if isReturnBusy { ProgressView().controlSize(.small) } }
                }
                .font(Theme.Font.captionStrong)
                .themedButton(prominent: true)
                .disabled(isAnyBusy)
                .accessibilityIdentifier("to-verify.return.submit.\(todo.id)")
            }

            if isReturnBusy {
                Text("Sending return… [To Verify]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .accessibilityIdentifier("to-verify.return.sending.\(todo.id)")
            } else if case .failed(let message)? = returnOutcome {
                Text(message)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("to-verify.return.error.\(todo.id)")
            }
        }
        .padding(.top, Theme.Space.xs)
    }

    // MARK: - Helpers

    private var settledOutcomeText: String? {
        if let returnOutcome {
            switch returnOutcome {
            case .returned(let delivered):
                return delivered
                    ? String(localized: "Returned for rework [To Verify]")
                    : String(localized: "Return recorded; Agent delivery failed. Open the main conversation to continue. [To Verify]")
            case .alreadyHandled:
                return String(localized: "Already handled")
            case .busy, .failed:
                break
            }
        }
        switch passOutcome {
        case .taken?: return String(localized: "Accepted")
        case .alreadyHandled?: return String(localized: "Already handled")
        case .hubTooOld?: return String(localized: "The hub is too old for this button")
        case .completed?, .marked?, .busy?, nil: return nil
        }
    }

    private func waitMeta(_ card: ToVerifyPresentation.Card) -> String? {
        guard card.waitedSeconds > 0 else { return nil }
        let wait = Duration.seconds(max(card.waitedSeconds, 60))
            .formatted(.units(allowed: [.days, .hours, .minutes], width: .narrow, maximumUnitCount: 2))
        return String(localized: "Waited \(wait)")
    }

    private static func linkIcon(_ kind: ToVerifyPresentation.DeliverableLink.Kind) -> String {
        switch kind {
        case .pr: Theme.Icon.pullRequest
        case .deploy: Theme.Icon.servedPage
        case .doc: Theme.Icon.document
        case .link: Theme.Icon.link
        }
    }

    private static func badgeColor(_ tone: ToVerifyPresentation.DeliverableLink.Tone) -> Color {
        switch tone {
        case .positive: Theme.positive
        case .caution: Theme.cautionText
        case .danger: Theme.danger
        case .neutral: .secondary
        }
    }

    private static func criterionSymbol(_ mark: ReviewCheckItem.Mark) -> String {
        switch mark {
        case .met: Theme.Icon.done
        case .missing: Theme.Icon.unmet
        case .open: Theme.Icon.time
        case .unchecked: Theme.Icon.notChecked
        }
    }

    private static func criterionColor(_ mark: ReviewCheckItem.Mark) -> Color {
        switch mark {
        case .met: Theme.positive
        case .missing: Theme.danger
        case .open, .unchecked: .secondary
        }
    }

    private static func viewerItems(for images: [ToVerifyPresentation.DeliverableImage]) -> [ViewerImage] {
        images.map { image in
            switch image.source {
            case .machineFile(let ref):
                return ViewerImage(file: ref, download: ref, title: image.label, detail: image.caption)
            case .remoteURL(let url):
                let path = ReplyPictureSource.path(url.absoluteString, size: ReplyPictureSource.viewerSize)
                return ViewerImage(url: path, title: image.label, detail: image.caption ?? ReplyPictureSource.host(url.absoluteString))
            }
        }
    }
}

/// Compact deliverable screenshot thumbnail decoded off the main thread (docs/apple/performance.md P8); tap opens `ImageViewer`.
private struct ToVerifyImageThumb: View {
    var image: ToVerifyPresentation.DeliverableImage
    var open: () -> Void
    @Environment(\.displayScale) private var scale
    @State private var loaded: UIImage?
    @State private var failed = false

    private var pixelSide: CGFloat {
        max(Theme.Size.box64 * scale, Theme.Size.box64)
    }

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
        let shown = loaded ?? cachedImage
        Button(action: open) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Theme.Fill.well
                    .overlay {
                        if let shown {
                            Image(uiImage: shown).resizable().scaledToFill()
                        } else if failed {
                            ThemedIcon(Theme.Icon.photo)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                        } else {
                            ProgressView().controlSize(.small)
                        }
                    }
                    .scaledFrame(width: Theme.Size.box64, height: Theme.Size.box64)
                    .clipShape(shape)
                    .overlay(shape.stroke(Theme.cardStroke, lineWidth: Theme.Size.hairline))
                Text(image.label)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .scaledFrame(width: Theme.Size.box64, alignment: .leading)
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(image.label)
        .accessibilityHint(String(localized: "Image, tap to enlarge"))
        .task(id: image.id) {
            if cachedImage != nil { return }
            switch image.source {
            case .machineFile(let ref):
                if let img = try? await ChatImageLoader.image(ref, side: pixelSide) {
                    guard !Task.isCancelled else { return }
                    loaded = img
                } else {
                    guard !Task.isCancelled else { return }
                    failed = true
                }
            case .remoteURL(let url):
                let path = ReplyPictureSource.path(url.absoluteString, size: Int(pixelSide))
                if let img = await LarkMedia.shared.image(path, size: Int(pixelSide), maxPixel: pixelSide) {
                    guard !Task.isCancelled else { return }
                    loaded = img
                } else {
                    guard !Task.isCancelled else { return }
                    failed = true
                }
            }
        }
    }

    private var cachedImage: UIImage? {
        switch image.source {
        case .machineFile(let ref):
            return ChatImageLoader.cached(ref, side: pixelSide)
        case .remoteURL(let url):
            let path = ReplyPictureSource.path(url.absoluteString, size: Int(pixelSide))
            return LarkMedia.shared.cached(path, size: Int(pixelSide))
        }
    }
}
