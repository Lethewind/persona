import SwiftUI

/// Compact summary header for a unified background fold group or a standalone server background fold. Reuses the
/// existing quiet disclosure row (`ChatRecordDisclosure`) used by supervision and background records.
struct BackgroundFoldGroupRow: View {
    var summary: String
    var live: Bool
    var open: Bool
    var identifier: String = "background-fold-group"
    var toggle: () -> Void
    var onOpen: () -> Void

    var body: some View {
        ChatRecordDisclosure(title: summary, open: open, identifier: identifier, touchTarget: true, toggle: toggle)
            .task(id: open) {
                if open { onOpen() }
            }
            .accessibilityValue(Text(open ? String(localized: "Expanded") : String(localized: "Collapsed")))
    }
}

/// Loading, retry or load-more row inside an expanded server background fold. Uses the same quiet caption row and
/// retry treatment as `FoldedWorkRow`.
struct BackgroundFoldStatusRow: View {
    var notice: BackgroundFoldNotice
    var retry: () -> Void
    var expand: () -> Void

    var body: some View {
        Group {
            switch notice {
            case .loading:
                HStack(spacing: Theme.Space.s) {
                    ProgressView().controlSize(.small)
                    Text("Loading background details… [Background Fold]").lineLimit(1)
                    Spacer(minLength: 0)
                }
            case .failed:
                HStack(spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.error).foregroundStyle(Theme.caution)
                    Text("Failed to load background details [Background Fold]").lineLimit(2)
                    Spacer(minLength: 0)
                    Button(String(localized: "Retry [Background Fold]"), action: retry)
                        .lineLimit(1)
                        .fixedSize()
                }
            case .more:
                HStack(spacing: Theme.Space.s) {
                    Button(String(localized: "Load more details [Background Fold]"), action: expand)
                        .lineLimit(1)
                    Spacer(minLength: 0)
                }
            }
        }
        .font(Theme.Font.caption)
        .foregroundStyle(.secondary)
        .scaledFrame(minHeight: Theme.Size.wellXS)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
