import AVKit
import SwiftUI

/// The files a sent message carries (`AttachedFile`), above its text: one card each, a video or a recording to play,
/// any other file to open (#8361). More than `foldAt` show `folded` and a row that opens the rest in place.
struct AttachedFileCards: View {
    @Environment(\.fileScope) private var scope
    @Environment(\.openFile) private var openFile
    var files: [AttachedFile]
    @State private var all = false

    /// More than this many fold (as a queue, or several forwards, past a few).
    nonisolated static let foldAt = 4
    /// What a folded list shows.
    nonisolated static let folded = 3

    /// The cards shown: all of them, or the first `folded` while folded.
    nonisolated static func shown(_ files: [AttachedFile], all: Bool) -> [AttachedFile] {
        files.count > foldAt && !all ? Array(files.prefix(folded)) : files
    }

    var body: some View {
        let shown = Self.shown(files, all: all)
        VStack(alignment: .trailing, spacing: Theme.Space.sm) {
            ForEach(shown, id: \.path) { f in
                if f.playable {
                    AttachedVideoCard(file: f, machine: scope?.machine)
                } else {
                    AttachedDocumentCard(file: f, open: openFile?.open)
                }
            }
            if files.count > Self.foldAt {
                // The list's last row says how many files there are in all (3.10.1 `.all(n, unit: .files)`, #23900).
                Button {
                    withAnimation(Theme.Motion.state) { all.toggle() }
                } label: {
                    DisclosureLabel(kind: .all(files.count, unit: .files), open: all)
                        .tapTargetHeight()
                        .scaledFrame(maxWidth: Theme.Size.box280)
                        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
                        .contentShape(.rect(cornerRadius: Theme.Radius.card, style: .continuous))
                }
                .buttonStyle(.plain)
                .accessibilityValue(all ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
                .accessibilityIdentifier("file-cards-more")
            }
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
        .lookUpFiles(files.filter { !$0.playable }.map(\.path)) // is each still there (`AttachedDocumentCard`)
    }
}

/// A file sent with a message (#8361): its kind's mark, name and size; a tap opens it in the file viewer, to read it,
/// save it to Files or share it. One the computer no longer has (a temp directory cleared since) is dimmed and says so.
struct AttachedDocumentCard: View {
    @Environment(AppModel.self) private var model
    @Environment(\.fileScope) private var scope
    var file: AttachedFile
    var open: ((String) -> Void)?

    private var gone: Bool { scope.map { model.filePresence.kind(file.path, in: $0) == .missing } ?? false }

    private var detail: String {
        let size = file.size > 0 ? file.size.storageText : ""
        guard gone else { return size }
        return [size, String(localized: "No longer on the computer")].filter { !$0.isEmpty }.joined(separator: " · ")
    }

    var body: some View {
        let gone = gone
        Button { open?(file.path) } label: {
            HStack(spacing: Theme.Space.m) {
                ZStack {
                    RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                        .fill(gone ? Theme.Fill.chip : Theme.accent.opacity(0.14))
                    ThemedIcon(gone ? Theme.Icon.missingFile : FileViewer.symbol(for: file.name)).font(Theme.Font.heading)
                        .foregroundStyle(gone ? Color.secondary : Theme.accent)
                }
                .scaledFrame(width: Theme.Size.avatarL, height: Theme.Size.avatarL)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(file.name).font(Theme.Font.secondaryMedium).foregroundStyle(Color.primary)
                        .lineLimit(1).truncationMode(.middle)
                    if !detail.isEmpty {
                        Text(detail).font(Theme.Font.label.monospacedDigit()).foregroundStyle(.secondary).lineLimit(1)
                    }
                }
                Spacer(minLength: 0)
            }
            .padding(Theme.Space.s)
            .padding(.trailing, Theme.Space.xs)
            .scaledFrame(maxWidth: Theme.Size.box280, alignment: .leading)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            .contentShape(.rect(cornerRadius: Theme.Radius.card, style: .continuous))
            .opacity(gone ? 0.6 : 1)
        }
        .buttonStyle(.plain)
        .disabled(gone || open == nil)
        .contextMenu {
            Button { UIPasteboard.general.string = file.path } label: { Label("Copy Path", systemImage: Theme.Icon.copy) }
        }
        .accessibilityLabel(String(localized: "File \(file.name)"))
        .accessibilityValue(detail)
        .accessibilityHint(gone ? "" : String(localized: "Open"))
        .accessibilityIdentifier(gone ? "file-card-gone" : "file-card")
    }
}

/// A video sent with a message: name, size and length; a tap plays it in the system's player — this phone's copy
/// when there is one (`AttachedVideos`), else downloaded from the machine first (the card shows how far; a second
/// tap stops it). A download stopped or cut off keeps its bytes, and the card says how far it got: the next tap goes
/// on from there (#37542).
struct AttachedVideoCard: View {
    @Environment(AppModel.self) private var model
    var file: AttachedFile
    var machine: MachineRef?
    @State private var received: Int64?
    /// The size the hub gave for the download, else the one the message carries.
    @State private var expected: Int64?
    /// Bytes an unfinished download kept, nil when none.
    @State private var kept: Int64?
    @State private var task: Task<Void, Never>?
    /// The tap whose download `task` is: an older one ending does not clear a newer one.
    @State private var run = 0

    var body: some View {
        Button(action: tap) {
            HStack(spacing: Theme.Space.m) {
                ZStack {
                    RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous).fill(Theme.accent.opacity(0.14))
                    if received != nil {
                        ProgressView().controlSize(.small)
                    } else {
                        ThemedIcon(Theme.Icon.run).font(Theme.Font.heading).foregroundStyle(Theme.accent)
                    }
                }
                .scaledFrame(width: Theme.Size.avatarL, height: Theme.Size.avatarL)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(file.name).font(Theme.Font.secondaryMedium).foregroundStyle(Color.primary)
                        .lineLimit(1).truncationMode(.middle)
                    Text(status).font(Theme.Font.label.monospacedDigit()).foregroundStyle(.secondary).lineLimit(1)
                        .contentTransition(.numericText()) // the percent rolls as bytes come, not a cross-fade ten times a second
                }
                Spacer(minLength: 0)
            }
            .padding(Theme.Space.s)
            .padding(.trailing, Theme.Space.xs)
            .scaledFrame(maxWidth: Theme.Size.box280, alignment: .leading)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            .contentShape(.rect(cornerRadius: Theme.Radius.card, style: .continuous))
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Video \(file.name)")
        .accessibilityValue(status)
        .accessibilityHint(received != nil ? String(localized: "Stop download")
            : kept != nil ? String(localized: "Resume download") : String(localized: "Play"))
        .accessibilityIdentifier("video-card")
        .task(id: file.path) { await lookForKept() }
        .onDisappear { task?.cancel() }
    }

    private static let route = "file/download"
    private var query: [String: String] { ["path": file.path, "cwd": ""] }

    private var status: String {
        let total = expected ?? file.size
        if let received {
            guard total > 0 else { return String(localized: "Downloading \(received.storageText)") }
            let left = max(total - received, 0)
            return String(localized: "Downloading \(Self.percent(received, of: total))% · \(left.storageText) left")
        }
        if let kept, total > 0 { return String(localized: "\(Self.percent(kept, of: total))% downloaded · Tap to resume") }
        return file.detail
    }

    private static func percent(_ part: Int64, of total: Int64) -> Int { Int(Double(min(part, total)) / Double(total) * 100) }

    /// What an earlier download of this video kept (read off the main actor).
    private func lookForKept() async {
        guard received == nil, let machine, let api = model.api(machine.group) else { return }
        kept = await api.keptDownload("/api/v1/machines/\(machine.id)/\(Self.route)", query: query)?.received
    }

    private func tap() {
        if let task { // downloading: stop, keeping what came (the card says how far it got)
            task.cancel()
            self.task = nil
            kept = received.flatMap { $0 > 0 ? $0 : nil }
            received = nil
            return
        }
        guard let machine else { return }
        if let local = AttachedVideos.local(machine, file.path) { return play(local) }
        guard let api = model.api(machine.group) else {
            model.toast = Toast(String(localized: "Not connected to the hub [App Model 93d955]"), style: .error)
            return
        }
        received = kept ?? 0
        run += 1
        let mine = run
        let file = file
        let route = "/api/v1/machines/\(machine.id)/\(Self.route)"
        let query = query
        task = Task {
            // The half minute or so iOS gives an app leaving the screen, for the download to go on in.
            let lease = BackgroundTaskLease.begin(named: "video-download")
            let dir = FileManager.default.temporaryDirectory.appending(path: "attached-video-" + UUID().uuidString)
            defer {
                try? FileManager.default.removeItem(at: dir)
                lease.end()
            }
            do {
                try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
                let dest = dir.appending(path: (file.path as NSString).lastPathComponent)
                try await api.download(route, query: query, to: dest) { got, total in
                    Task { @MainActor in
                        guard run == mine, received != nil else { return }
                        received = got
                        if total > 0 { expected = total }
                    }
                }
                try Task.checkCancellation()
                guard try await AVURLAsset(url: dest).load(.isPlayable) else {
                    throw APIError(status: 0, message: String(localized: "This format or codec can't play on this device"))
                }
                try Task.checkCancellation()
                play(AttachedVideos.keep(dest, machine, file.path) ?? dest)
            } catch {
                if !error.isCancellation, let shown = error.shown { model.toast = Toast(String(localized: "Can't play “\(file.name)”: \(shown)"), style: .error) }
            }
            let left = await api.keptDownload(route, query: query)?.received
            guard run == mine else { return }
            kept = left
            task = nil
            received = nil
        }
    }

    private func play(_ url: URL) {
        SystemVideoPlayer.present(url)
    }
}

/// The system's full-screen player (AVPlayerViewController), presented over whatever is on top.
enum SystemVideoPlayer {
    static func present(_ url: URL) {
        let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
        let scene = scenes.first { $0.activationState == .foregroundActive } ?? scenes.first
        guard var top = scene?.keyWindow?.rootViewController ?? scene?.windows.first?.rootViewController else { return }
        while let next = top.presentedViewController, !next.isBeingDismissed { top = next }
        let vc = AVPlayerViewController()
        vc.player = AVPlayer(url: url)
        vc.modalPresentationStyle = .fullScreen
        top.present(vc, animated: true) { vc.player?.play() }
    }
}
