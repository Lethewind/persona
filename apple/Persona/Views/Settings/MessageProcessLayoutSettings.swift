#if os(iOS)
import PersonaModuleAPI
import PersonaWire
import SwiftUI

struct MessageProcessLayoutSettings: View {
    @Environment(AppModel.self) private var model
    private let region = MessageProcessBlock.regionID

    var body: some View {
        let reader = model.hub?.uiPlacementEditor
        let editor = reader?.editor(in: region)
        let layout = MessageProcessLayout(reader?.projection(in: region), on: HubLink.placementScope)
        SettingsForm {
            Section {
                LayoutPlacementStatus(editor: editor, id: "message-blocks-status")
                ForEach(Array(layout.order.enumerated()), id: \.element) { index, block in
                    row(block, at: index, in: layout, reader: reader)
                }
            } footer: {
                footer(showsBackgroundActivity: layout.order.contains(.backgroundActivity))
            }
            LayoutRegionActions(reader: reader, region: region, title: "Message Blocks & Order")
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Message Blocks & Order"))
        .navigationBarTitleDisplayMode(.inline)
    }

    private func row(_ block: MessageProcessBlock, at position: Int, in layout: MessageProcessLayout, reader: UIPlacementReader?) -> some View {
        let enabled = reader?.editor(for: block.id, in: region).status == .ready
        let title = VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(block.title)
            if !block.canHide {
                Text("Always Shown").font(Theme.Font.caption).foregroundStyle(.secondary)
            }
        }
        .accessibilityElement(children: .combine)
        .accessibilityValue("\(position + 1) of \(layout.order.count)")
        let controls = HStack(spacing: Theme.Space.s) {
            if block.canHide {
                visibility(block, shown: isExpanded(block, in: layout), reader: reader)
                    .disabled(!enabled)
            }
            move("Move Up", icon: Theme.Icon.up, block: block, neighbor: layout.order.prefix(position).last,
                 before: true, reader: reader)
                .accessibilityLabel("Move \(String(localized: block.title)) up")
                .disabled(!enabled || position == layout.order.startIndex)
                .accessibilityIdentifier("message-block-up-\(block.rawValue)")
            move("Move Down", icon: Theme.Icon.down, block: block, neighbor: layout.order.dropFirst(position + 1).first,
                 before: false, reader: reader)
                .accessibilityLabel("Move \(String(localized: block.title)) down")
                .disabled(!enabled || position == layout.order.count - 1)
                .accessibilityIdentifier("message-block-down-\(block.rawValue)")
        }
        return ViewThatFits(in: .horizontal) {
            HStack(spacing: Theme.Space.s) {
                title.fixedSize()
                Spacer(minLength: 0)
                controls
            }
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                title
                controls
            }
        }
        .accessibilityElement(children: .contain)
    }

    private func footer(showsBackgroundActivity: Bool) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if showsBackgroundActivity {
                Text("Background activity is folded into one expandable line by default. Choose Expand to show every background round.")
            }
            Text("Use the arrows to change the order of blocks in each reply.")
        }
    }

    /// Whether the block is shown/expanded: the governed background fold is inverted (`hidden` folds, `pinned`
    /// expands), falling back to the legacy profile setting when the hub omits the leaf.
    private func isExpanded(_ block: MessageProcessBlock, in layout: MessageProcessLayout) -> Bool {
        block == .backgroundActivity
            ? !(layout.foldsBackgroundActivity ?? model.mainBackgroundFolded)
            : layout.shows(block)
    }

    @ViewBuilder
    private func visibilityOptions(_ block: MessageProcessBlock) -> some View {
        if block == .backgroundActivity {
            Text("Fold").lineLimit(1).tag(false)
            Text("Expand").lineLimit(1).tag(true)
        } else {
            Text("Show").lineLimit(1).tag(true)
            Text("Hide").lineLimit(1).tag(false)
        }
    }

    private func visibilityValue(_ block: MessageProcessBlock, shown: Bool) -> Text {
        if block == .backgroundActivity { return shown ? Text("Expanded") : Text("Collapsed") }
        return shown ? Text("Shown [Sidebar Visibility]") : Text("Hidden [Sidebar Visibility]")
    }

    private func visibilityHint(_ block: MessageProcessBlock) -> Text {
        block == .backgroundActivity
            ? Text("Choose whether background activity is folded or expanded.")
            : Text("Choose whether this block appears in replies.")
    }

    private func visibility(_ block: MessageProcessBlock, shown: Bool, reader: UIPlacementReader?) -> some View {
        Picker(selection: Binding(get: { shown }, set: { shown in
            Task {
                guard let reader, model.hub?.uiPlacementEditor === reader else { return }
                await reader.edit(.setVisibility(shown ? .pinned : .hidden), entry: block.id, in: region)
            }
        })) {
            visibilityOptions(block)
        } label: {
            Text(block.title)
        }
        .labelsHidden()
        .pickerStyle(.menu)
        .fixedSize(horizontal: true, vertical: false)
        .accessibilityLabel(Text(block.title))
        .accessibilityValue(visibilityValue(block, shown: shown))
        .accessibilityHint(visibilityHint(block))
        .accessibilityIdentifier("message-block-visibility-\(block.rawValue)")
    }

    private func move(_ title: LocalizedStringKey, icon: String, block: MessageProcessBlock,
                      neighbor: MessageProcessBlock?, before: Bool, reader: UIPlacementReader?) -> some View {
        Button {
            Task {
                guard let reader, let neighbor, model.hub?.uiPlacementEditor === reader else { return }
                await reader.moveBefore(before ? block.id : neighbor.id, before: before ? neighbor.id : block.id, in: region)
            }
        } label: {
            Label(title, systemImage: icon)
                .labelStyle(.iconOnly)
                .tapTargetFrame()
                .contentShape(.rect)
        }
        .buttonStyle(.borderless)
        .accessibilityHint("Changes the order of blocks in each reply.")
        .disabled(neighbor.map { reader?.editor(for: $0.id, in: region).status != .ready } ?? true)
    }
}

extension MessageProcessBlock {
    // Internal (not private) so PersonaTests can pin the exhaustive title mapping; a new case must gain a title or
    // the iOS build's switch exhaustiveness check fails first.
    nonisolated var title: LocalizedStringResource {
        switch self {
        // Reuses the existing trilingual "Background activity" catalog key (#36203); the exhaustive branch keeps
        // the iOS Settings build green and the title-mapping test pins every case.
        case .backgroundActivity: "Background activity"
        case .thinking: "Thinking Process"
        case .workSteps: "Work Steps"
        case .answer: "Assistant Reply"
        case .turnChanges: "Changed Files"
        }
    }
}
#endif
