import PersonaModuleAPI
import MarkdownUI
import PDFKit
import PersonaKit
import SwiftUI
import PersonaWire

nonisolated struct FileContent: Decodable, Sendable {
    var path: String
    var name: String
    var size: Int64
    var mime: String?
    var text: String?
    var data: String?
    var truncated: Bool
    var isDir: Bool
    var entries: [String]?
    /// Where this page starts, and where the next one does (0 / nil: the end). Older nodes send neither.
    var offset: Int64?
    var next: Int64?
    /// Asked with `stream=1` (hub feature `file_stream`): a binary file comes described, its bytes from `/file/download`.
    var stream: Bool?
    var revision: String?

    /// MIME parameters do not change how the payload is previewed.
    var mediaType: String { (mime ?? "").split(separator: ";", maxSplits: 1).first?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() ?? "" }

    /// Sniff UTF-8 plain text without an extension allowlist. Called off the main actor for byte payloads.
    func decodedText() -> String? {
        if let text { return text }
        guard let data, let bytes = Data(base64Encoded: data) else { return nil }
        if mediaType.hasPrefix("text/") { return String(decoding: bytes, as: UTF8.self) }
        return Self.plainText(bytes)
    }

    /// Bytes as text when they are UTF-8 without control bytes (a file in an archive, too, #23801): binary control
    /// bytes (including ZIP's PK header) must not turn Office files into code previews.
    static func plainText(_ bytes: Data) -> String? {
        guard !bytes.contains(where: { $0 < 0x20 && $0 != 0x09 && $0 != 0x0a && $0 != 0x0c && $0 != 0x0d && $0 != 0x1b }) else { return nil }
        return String(data: bytes, encoding: .utf8)
    }

    enum CodingKeys: String, CodingKey {
        case path, name, size, mime, text, data, truncated, entries, offset, next, stream, revision
        case isDir = "is_dir"
    }
}

nonisolated extension APIClient {
    /// A file or a directory on a machine; a text file bigger than a page from `offset` (the page before's `next`).
    /// `stream`: a binary file without its bytes (hub feature `file_stream`, docs/protocol/protocol.md「File preview」).
    func file(machine: String, path: String, cwd: String?, offset: Int64 = 0, stream: Bool = false) async throws -> FileContent {
        try await get("/api/v1/machines/\(machine)/file",
                      query: ["path": path, "cwd": cwd ?? "", "offset": offset > 0 ? String(offset) : "", "stream": stream ? "1" : ""])
    }

    /// A whole file's bytes (`/file/download`), for what is drawn from memory (images, PDFs); `maxBytes`: a bigger file
    /// stops downloading there and fails.
    func fileBytes(machine: String, path: String, cwd: String?, maxBytes: Int? = nil) async throws -> Data {
        try await request("GET", "/api/v1/machines/\(machine)/file/download", query: ["path": path, "cwd": cwd ?? ""], timeout: 120,
                          maxResponseBytes: maxBytes)
    }
}

/// A file mentioned in a conversation, opened on the machine the session runs on.
nonisolated struct FileRef: Identifiable, Hashable, Sendable {
    /// The group of hubs the machine is in (docs/protocol/multi-hub.md).
    var group: String = ""
    var machineID: String
    var path: String
    var cwd: String?
    /// The line to show (1-based), from a message's `path:12`: the viewer scrolls to it and marks it.
    var line: Int? = nil
    /// A file inside the archive at `path`, opened on its own (#23801): its bytes come from `…/file/archive/entry`.
    var entry: ArchiveEntryRef? = nil
    var id: String { MachineRef(group: group, id: machineID).path + ":" + path + (entry.map { "!/" + $0.path } ?? "") }
    var machineRef: MachineRef { MachineRef(group: group, id: machineID) }
}

nonisolated enum FilePaths {
    private static let memo = TextMemo<[String]>()

    /// File-looking paths in text (`PathRefs`: without their lines), in order, without duplicates or URL fragments
    /// (memoized: rows ask on every redraw). The ones not there on the machine are left out where they are shown.
    static func find(in text: String, limit: Int = 12) -> [String] {
        limit == 12 ? memo(text) { scan($0, limit: 12) } : scan(text, limit: limit)
    }

    /// A path in backticks is whole here: the paths inside a span that is one are not chips of their own (its folder,
    /// the words before a space), they would only repeat it.
    private static func scan(_ text: String, limit: Int) -> [String] {
        let refs = PathRefs.find(in: text, limit: 80)
        let spans = refs.filter(\.whole).map(\.range)
        let kept = refs.filter { r in r.whole || !spans.contains { NSIntersectionRange($0, r.range).length > 0 } }
        return PathRefs.unique(kept, limit: limit)
    }

    /// A picture (`ViewedImages.pictureExtensions`): a thumbnail under an answer rather than a chip (`ReplyFileRows`, #25541).
    static func isPicture(_ path: String) -> Bool {
        ViewedImages.pictureExtensions.contains((path as NSString).pathExtension.lowercased())
    }

    /// A picture, a video or a sound: keeps its chip under the message even when its words link it (#1706).
    static func isMedia(_ path: String) -> Bool {
        let name = (path as NSString).lastPathComponent
        let ext = (name as NSString).pathExtension.lowercased()
        return ["png", "jpg", "jpeg", "gif", "webp", "heic"].contains(ext)
            || VideoFileType.matches(name: name, mime: nil) || AudioFileType.matches(name: name, mime: nil)
    }
}

/// Tappable chips for the paths a message mentions that are there on the conversation's machine (`FilePresence`;
/// the row asks with `lookUpFiles`). The others stay plain text in the message.
struct FileChips: View {
    @Environment(AppModel.self) private var model
    @Environment(\.fileScope) private var scope
    var paths: [String]
    var open: (String) -> Void

    private var shown: [String] {
        guard let scope else { return [] }
        return Array(paths.filter { model.filePresence.linkable($0, in: scope) }.prefix(6))
    }

    var body: some View {
        let shown = shown
        if !shown.isEmpty {
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: Theme.Space.sm) {
                    ForEach(shown, id: \.self) { p in
                        Button { open(p) } label: {
                            LinkBadge(symbol: FileViewer.symbol(for: p),
                                      text: (p as NSString).lastPathComponent.isEmpty ? p : (p as NSString).lastPathComponent)
                        }
                        .buttonStyle(.plain)
                        .accessibilityIdentifier("file-chip-" + p)
                        .contextMenu { Button { UIPasteboard.general.string = p } label: { Label("Copy Path", systemImage: Theme.Icon.copy) } }
                    }
                }
            }
            .scrollClipDisabled()
        }
    }
}

/// Asks whether a row's paths are there (`FilePresence`) as it appears, so `FileChips` can link them: on the row
/// itself, which always appears (an empty chip row would not).
struct LookUpFiles: ViewModifier {
    @Environment(AppModel.self) private var model
    @Environment(\.fileScope) private var scope
    var paths: [String]

    func body(content: Content) -> some View {
        content.task(id: paths) {
            guard !paths.isEmpty, let scope else { return }
            model.filePresence.ask(paths, in: scope, api: model.api(scope.machine.group))
        }
    }
}

extension View {
    func lookUpFiles(_ paths: [String]) -> some View { modifier(LookUpFiles(paths: paths)) }
}

/// Reads a file (or lists a directory) on a machine (docs/apple/ios.md「File viewer」): code colored by its language with
/// line numbers, JSON as a foldable outline, Markdown rendered (or its source), images and PDFs inline, Office and
/// iWork documents in QuickLook (`QuickLookFileView`). Text shows
/// at once and is colored in the background; a file bigger than a page loads the next one as the end comes near.
struct FileViewer: View {
    @Environment(AppModel.self) private var model
    private var layout: SecondaryLayout<FilePreviewPlacement> { SecondaryLayout(model.link(ref.group)) }
    @Environment(\.dismiss) private var dismiss
    @Environment(\.showInFiles) private var showInFiles
    @State var ref: FileRef
    var key: SessionKey? = nil
    @State private var page: FileViewerModel?
    @State private var history: [FileRef] = []
    @State private var archiveFilterPresented = false
    /// The archive a file was opened from (#23801): Back shows it again as it was, without listing it again.
    @State private var parked: FileViewerModel?
    #if DEBUG
    @State private var didOpenDebugEntry = false
    #endif
    @State private var sheet: FileSheet?
    @State private var viewingImage: ImageViewing?
    #if os(iOS)
    @State private var saver = FileSaveModel()
    #endif

    var body: some View {
        NavigationStack {
            content
                .navigationTitle(page?.file?.name ?? ref.entry?.name ?? (ref.path as NSString).lastPathComponent)
                .navigationSubtitleWhenSupported(ref.entry?.archiveName ?? model.machine(ref.machineRef)?.name ?? ref.machineID)
                .navigationBarTitleDisplayMode(.inline)
                .pageToolbar {
                    // ‹ after following a file link, else the sheet's ✕ (#9653).
                    if let back = history.last {
                        ToolbarItem(placement: .topBarLeading) {
                            Button { history.removeLast(); ref = back } label: { ToolbarIcon(Theme.Icon.back) }
                                .tint(.primary)
                                .accessibilityLabel("Back [Task Sheets 572cf4]")
                        }
                    } else {
                        SheetClose(id: "file-close") { dismiss() }
                    }
                    if layout.choice(.previewReload) == .pinned {
                        ToolbarItem(placement: .primaryAction) { reloadButton }
                    }
                    if layout.choice(.viewMode) == .pinned, let page {
                        ToolbarItem(placement: .primaryAction) { modeButton(page) }
                    }
                    #if os(iOS)
                    if layout.choice(.edit) == .pinned {
                        ToolbarItem(placement: .primaryAction) { editItem }
                    }
                    if (ref.entry == nil || layout.shows(.archiveEntryDownload)), page?.kind != .directory, page?.missing != true, page?.entryProblem == nil,
                       page?.archive?.problem != .notFound, page?.preview?.archiveProblem == nil,
                       page?.audio?.archiveProblem == nil { // a file that is gone or refused has nothing to save
                        ToolbarItem(placement: .primaryAction) { download }
                    }
                    #endif
                    ToolbarItem(placement: .primaryAction) { menu }
                }
                #if os(iOS)
                .fullScreenCover(item: editorCover) { target in
                    FileEditSheet(edit: target.model) { Task { await open() } }
                }
                .safeAreaInset(edge: .bottom) {
                    if let p = saver.progress {
                        AttachmentRow(symbol: Theme.Icon.save, name: p.name,
                                      status: p.total > 0 ? "\(p.done.storageText) / \(p.total.storageText)" : p.done.storageText,
                                      progress: p.total > 0 ? Double(min(p.done, p.total)) / Double(p.total) : nil,
                                      removeLabel: String(localized: "Cancel download of \(p.name)")) { saver.cancel() }
                            .padding(.horizontal, Theme.Space.l)
                            .padding(.bottom, Theme.Space.s)
                            .accessibilityIdentifier("file-download-progress")
                    }
                }
                #endif
                .task(id: ref) { await open() }
                .onChange(of: layout.choice(.archiveFilter)) { _, choice in
                    if choice == .hidden { page?.archive?.filter = ""; archiveFilterPresented = false }
                }
                .navigationDestination(isPresented: Binding(get: { viewingImage != nil }, set: { if !$0 { viewingImage = nil } })) {
                    if let viewingImage {
                        Group {
                            if let viewed = viewingImage.viewed {
                                ImageViewer(items: viewed, index: viewingImage.index, closeID: "file-zoom-close")
                            } else {
                                ImageViewer(images: viewingImage.images, index: viewingImage.index,
                                            conversation: viewingImage.conversation, closeID: "file-zoom-close")
                            }
                        }
                        .toolbar(.hidden, for: .navigationBar)
                    }
                }
        }
        .onAppear { FrameMeter.shared.start((ref.path as NSString).lastPathComponent) }
        .onDisappear {
            FrameMeter.shared.stop()
            page?.close()
            if parked !== page { parked?.close() }
            #if os(iOS)
            saver.cancel()
            #endif
        }
        .environment(\.openLink, openLink)
        // The file and its Markdown images use this stack. Closing the picture returns to the open file.
        .environment(\.viewImages, { viewingImage = $0 })
        .environment(\.openURL, OpenURLAction { url in
            guard ["http", "https"].contains(url.scheme?.lowercased() ?? "") else {
                return .systemAction
            }
            openLink(url)
            return .handled
        })
        #if os(iOS)
        .fileMover(isPresented: Binding(get: { saver.exporting != nil }, set: { if !$0 { saver.exported(nil, model: model) } }),
                   file: saver.exporting) { saver.exported($0, model: model) }
        .onChange(of: saver.sharing?.id) { _, _ in shareIfReady() }
        #endif
        .sheet(item: detailsSheet, onDismiss: shareIfReady) { route in
            switch route {
            case .link(let target):
                LinkSheet(target: target, key: key)
            #if os(iOS)
            case .editor:
                EmptyView()
            case .share(let shared):
                FileShareSheet(url: shared.url) { sheet = nil }
                    .presentationDetents([.medium, .large])
                    .ignoresSafeArea()
                    .onDisappear { saver.shared() }
            #endif
            }
        }
    }

    private enum FileSheet: Identifiable {
        case link(LinkTarget)
        #if os(iOS)
        case editor(EditTarget)
        case share(SharedFile)
        #endif

        var id: String {
            switch self {
            case .link(let target): "link:" + target.id
            #if os(iOS)
            case .editor(let target): "editor:" + target.id.uuidString
            case .share(let shared): "share:" + shared.id.uuidString
            #endif
            }
        }
    }

    private var detailsSheet: Binding<FileSheet?> {
        Binding {
            #if os(iOS)
            if case .editor = sheet { return nil }
            #endif
            return sheet
        } set: { value in
            #if os(iOS)
            if case .editor = sheet { return }
            #endif
            sheet = value
        }
    }

    #if os(iOS)
    private struct EditTarget: Identifiable {
        let id = UUID()
        let model: FileEditModel
    }

    private var editorCover: Binding<EditTarget?> {
        Binding {
            if case .editor(let target) = sheet { return target }
            return nil
        } set: { value in
            if value == nil, case .editor = sheet { sheet = nil }
        }
    }
    #endif

    private func shareIfReady() {
        #if os(iOS)
        if sheet == nil, let shared = saver.sharing { sheet = .share(shared) }
        #endif
    }

    private func openLink(_ url: URL) {
        let machine = ref.machineRef
        if let port = PortLinks.link(url, hostnames: model.hostnames(of: machine)) {
            Task {
                do {
                    let forwarded = try await model.forwardedURL(port, machine: machine)
                    let name = model.machine(machine)?.title ?? machine.id
                    sheet = .link(LinkTarget(url: forwarded, forwarded: "\(name) :\(port.port)"))
                } catch {
                    model.toast = Toast(error.localizedDescription, style: .error)
                }
            }
        } else {
            sheet = .link(LinkTarget(url: url))
        }
    }

    private func open() async {
        page?.video?.stop()
        page?.preview?.stop()
        page?.audio?.stop()
        if let parked, parked.ref == ref { // Back from a file in an archive: the list as it was
            page?.close()
            page = parked
            self.parked = nil
            return
        }
        if page !== parked { page?.close() }
        let features = model.features(ref.group)
        let p = FileViewerModel(ref: ref, api: model.api(ref.group), stream: features.contains("file_stream"),
                                archives: features.contains(ArchiveFileType.feature))
        page = p
        await p.load()
        #if DEBUG
        if !didOpenDebugEntry, ref.entry == nil, let archive = p.archive, let tree = archive.tree,
           let target = UserDefaults.standard.string(forKey: "openArchiveEntry"), !target.isEmpty,
           let index = tree.nodes.firstIndex(where: { $0.path == target }),
           let entry = archive.entryRef(index) {
            didOpenDebugEntry = true
            archive.lastOpened = index
            openEntry(entry)
        }
        #endif
    }

    /// A file in the archive shown, opened on its own with Back to the list (#23801).
    private func openEntry(_ entry: FileRef) {
        parked = page
        history.append(ref)
        ref = entry
    }

    /// The archive changed under an opened file: back to the list, read again.
    private func reloadArchive() {
        parked = nil
        if ref.entry != nil, let back = history.last {
            history.removeLast()
            ref = back
        } else {
            Task { await open() }
        }
    }

    @ViewBuilder private var content: some View {
        if let page, let file = page.file {
            switch page.kind {
            case .directory:
                List(file.entries ?? [], id: \.self) { e in
                    Button {
                        history.append(ref)
                        ref = FileRef(group: ref.group, machineID: ref.machineID, path: (file.path as NSString).appendingPathComponent(e), cwd: ref.cwd)
                    } label: {
                        Label(e, systemImage: e.hasSuffix("/") ? Theme.Icon.folder : FileViewer.symbol(for: e))
                            .foregroundStyle(Color.primary)
                    }
                }
                .themedPage()
            case .html where !page.showSource:
                HTMLFileView(html: page.text ?? "", path: file.path, fetch: page.fetch,
                             scripts: page.htmlScripts, network: page.htmlNetwork, onLink: openLink)
            case .notebook where !page.showSource && page.notebook != nil:
                if let notebook = page.notebook { NotebookFileView(notebook: notebook) }
            case .table where !page.showSource:
                if let table = page.table { TableFileView(model: table) }
            case .table where page.preview != nil:
                if let preview = page.preview { QuickLookFileView(model: preview) }
            case .markdown where !page.showSource:
                MarkdownFile(page: page, home: model.machine(ref.machineRef)?.home, loadImage: loadImageFile)
            case .markdown, .json, .code, .table, .notebook, .html:
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    meta(page).padding(.horizontal, Theme.Space.l)
                    if let source = page.shownSource {
                        CodeLines(source: source, version: page.version, onNearEnd: { Task { await page.loadMore() } },
                                  onFirstLines: page.shown, focus: page.focusLine)
                            .clipShape(.rect(cornerRadius: Theme.Radius.control, style: .continuous))
                            .padding(.horizontal, Theme.Space.m)
                            .accessibilityIdentifier("file-code")
                    } else {
                        ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
                    }
                }
                .padding(.top, Theme.Space.s)
            case .image:
                ScrollView {
                    meta(page).padding(.horizontal, Theme.Space.l)
                    if let preview = page.imagePreview, let bytes = page.imageBytes {
                        Button {
                            viewingImage = ImageViewing(images: [], index: 0, conversation: [], source: "",
                                                       viewed: [ViewerImage(bytes: bytes, title: file.name)])
                        } label: {
                            Image(uiImage: preview).resizable().scaledToFit()
                                .clipShape(.rect(cornerRadius: Theme.Radius.control))
                                .overlay(RoundedRectangle(cornerRadius: Theme.Radius.control)
                                    .stroke(Theme.cardStroke, lineWidth: Theme.Size.hairline))
                                .frame(maxWidth: .infinity)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel(file.name)
                        .accessibilityHint("View full size")
                        .accessibilityIdentifier("file-image")
                        .padding(Theme.Space.l)
                    } else {
                        ImageNotLoaded(canRetry: false) {}
                            .padding(Theme.Space.l)
                    }
                }
            case .pdf:
                if let doc = page.pdfDocument {
                    PDFKitView(document: doc)
                } else {
                    EmptyStateView(symbol: Theme.Icon.missingFile, title: String(localized: "Can't Preview"),
                                   message: "\(file.mime ?? String(localized: "Binary file")) · \(file.size.storageText)")
                }
            case .video:
                if let video = page.video { VideoFileView(model: video) }
            case .quickLook:
                if let preview = page.preview {
                    if let problem = preview.archiveProblem {
                        ArchiveProblemView(problem: problem,
                                           retry: problem == .changed ? { reloadArchive() } : { Task { await preview.load() } },
                                           download: problem == .notFound ? nil : downloadArchive)
                    } else {
                        QuickLookFileView(model: preview)
                    }
                }
            case .audio:
                if let audio = page.audio {
                    if let problem = audio.archiveProblem {
                        ArchiveProblemView(problem: problem,
                                           retry: problem == .changed ? { reloadArchive() } : { Task { await audio.load() } },
                                           download: problem == .notFound ? nil : downloadArchive)
                    } else {
                        AudioFileView(model: audio)
                    }
                }
            case .archive:
                if let archive = page.archive {
                    ArchiveFileView(model: archive, open: openEntry, retry: { Task { await open() } },
                                    downloadArchive: downloadArchive, saveEntry: saveEntry,
                                    showsFilter: layout.shows(.archiveFilter) || (layout.choice(.archiveFilter) == .more && archiveFilterPresented))
                }
            case .empty:
                EmptyStateView(symbol: Theme.Icon.document, title: String(localized: "This File Is Empty"),
                               message: String(localized: "Reload to check for new content."))
                    .accessibilityIdentifier("file-empty")
            case .binary where page.ref.entry != nil:
                // A file in an archive: say why there is no preview, and offer the file itself.
                let large = page.entryTooLarge
                EmptyStateView(symbol: Theme.Icon.missingFile,
                               title: large ? String(localized: "File Is Too Large to Preview Here") : String(localized: "No Preview for This File"),
                               message: large ? String(localized: "Download this file to view it on your device.") : String(localized: "Download this file to open it on your device."),
                               action: downloadEntry.map { (String(localized: "Download File"), $0) })
                    .accessibilityIdentifier("archive-entry-no-preview")
            case .binary:
                EmptyStateView(symbol: Theme.Icon.missingFile, title: String(localized: "Can't Preview"),
                               message: "\(file.mime ?? String(localized: "Binary file")) · \(file.size.storageText)")
            }
        } else if let page, let problem = page.entryProblem {
            ArchiveProblemView(problem: problem, retry: problem == .changed ? { reloadArchive() } : { Task { await open() } },
                               download: problem == .notFound ? nil : downloadArchive)
        } else if let page, let progress = page.entryProgress {
            VStack(spacing: Theme.Space.m) {
                ProgressView(value: Double(progress.done), total: Double(max(progress.total, max(progress.done, 1))))
                Text("Downloading file…").font(Theme.Font.body)
                Text(progress.total > 0 ? progress.done.storageText + " / " + progress.total.storageText : progress.done.storageText)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            }
            .padding(Theme.Space.xl)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .accessibilityIdentifier("archive-entry-loading")
        } else if let page, let error = page.error {
            EmptyStateView(symbol: page.missing ? Theme.Icon.missingFile : Theme.Icon.error, title: String(localized: "Can't Open This File"),
                           message: page.missing ? missingText : error)
        } else {
            ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    /// What a file that is gone says (#18227): that it is gone, then the computer and the path it was at (against the
    /// conversation's folder when the message gave it relative); never a failure to try again.
    private var missingText: String {
        var path = ref.path
        if let cwd = ref.cwd, !cwd.isEmpty, !path.hasPrefix("/"), !path.hasPrefix("~") {
            path = (cwd as NSString).appendingPathComponent(path)
        }
        let machine = model.machine(ref.machineRef)
        return String(localized: "This file isn’t there anymore. It may have been deleted or moved.")
            + "\n" + "\(machine?.name ?? ref.machineID) · \(Fmt.path(path, home: machine?.home))"
    }

    #if os(iOS)
    /// Edit (#5829): text files up to 1 MB, read whole; the reason in the menu otherwise. Only where the hub writes files.
    @ViewBuilder private var editItem: some View {
        let features = model.features(ref.group)
        if let page, let file = page.file, page.kind != .directory, page.kind != .archive, ref.entry == nil,
           features.isEmpty || features.contains("file_write") {
            let limit = FileEditLimit.check(text: page.text, size: file.size, truncated: file.truncated, next: page.next)
            Button {
                let lang = SyntaxLanguage.detect(name: file.name, firstLine: page.text?.prefix(200).split(separator: "\n", maxSplits: 1).first.map(String.init))
                var whole = file
                whole.text = page.text // every page read (Edit is on only when that is the whole file)
                sheet = .editor(EditTarget(model: FileEditModel(ref: ref, file: whole, language: lang, api: model.api(ref.group))))
            } label: {
                if let reason = limit.reason {
                    Label { Text("Edit [File Viewer]"); Text(reason) } icon: { ThemedIcon(Theme.Icon.edit) }
                } else {
                    Label("Edit [File Viewer]", systemImage: Theme.Icon.edit)
                }
            }
            .disabled(limit != .editable)
            .accessibilityIdentifier("file-edit")
        }
    }

    /// Download (#5826): a tap saves a picture or a video to Photos and anything else through Save to Files; a long
    /// press offers the other ways. The bytes the viewer already holds are used when it has them.
    private var download: some View {
        let name = page?.file?.name ?? ref.entry?.name ?? (ref.path as NSString).lastPathComponent
        return Menu {
            if FileSaveKind.photosResource(name) != nil {
                Button { save(.photos) } label: { Label("Save to Photos", systemImage: Theme.Icon.photos) }
            }
            Button { save(.files) } label: { Label("Save to Files", systemImage: Theme.Icon.save) }
            Button { save(.share) } label: { Label("Share", systemImage: Theme.Icon.share) }
        } label: {
            ToolbarIcon(Theme.Icon.save)
        } primaryAction: {
            save(FileSaveKind.defaultTarget(name))
        }
        .tint(.primary)
        .disabled(saver.busy)
        .accessibilityLabel("Download")
        .accessibilityHint("Touch and hold for more ways to save")
        .accessibilityIdentifier("file-download")
    }

    private func save(_ target: FileSaveTarget) {
        let file = page?.file
        let name = file?.name ?? ref.entry?.name ?? (ref.path as NSString).lastPathComponent
        let size = file?.size ?? ref.entry?.size ?? 0
        // A picture already shown is saved from its bytes; a played video or a QuickLook copy from its file.
        Haptics.tap()
        saver.save(target, ref: ref, name: name, size: size, local: page?.localFile,
                   bytes: file?.truncated == false ? page?.imageBytes : nil, model: model)
    }
    #endif

    /// The whole archive, as the toolbar's Download saves it (an archive or entry that can't be previewed offers it).
    private var downloadArchive: (() -> Void)? {
        #if os(iOS)
        {
            Haptics.tap()
            var archiveRef = ref
            archiveRef.entry = nil
            let name = ref.entry?.archiveName ?? page?.archive?.listing?.name ?? page?.file?.name ?? (ref.path as NSString).lastPathComponent
            let size = ref.entry == nil ? (page?.archive?.listing?.size ?? page?.file?.size ?? 0)
                : (parked?.archive?.listing?.size ?? parked?.file?.size ?? 0)
            saver.save(.files, ref: archiveRef, name: name, size: size, local: nil, bytes: nil, model: model)
        }
        #else
        nil
        #endif
    }

    /// The file from the archive this page shows, as the toolbar's Download saves it.
    private var downloadEntry: (() -> Void)? {
        #if os(iOS)
        let name = page?.file?.name ?? ref.entry?.name ?? ""
        return { save(FileSaveKind.defaultTarget(name)) }
        #else
        nil
        #endif
    }

    /// One file of the archive saved or shared from the list, without opening it.
    private var saveEntry: ((FileRef, String, Int64, ArchiveEntrySave) -> Void)? {
        #if os(iOS)
        { entry, name, size, target in
            Haptics.tap()
            let to: FileSaveTarget = switch target { case .photos: .photos; case .files: .files; case .share: .share }
            saver.save(to, ref: entry, name: name, size: size, local: nil, bytes: nil, model: model)
        }
        #else
        nil
        #endif
    }

    private var reloadButton: some View {
        Button { Task { await open() } } label: { Label("Refresh", systemImage: Theme.Icon.reload) }
            .disabled(page != nil && page?.file == nil && page?.error == nil && page?.entryProblem == nil)
            .accessibilityIdentifier("file-reload")
    }

    @ViewBuilder private func modeButton(_ page: FileViewerModel) -> some View {
        switch page.kind {
        case .markdown:
            changeMode(page, title: page.showSource ? String(localized: "Render Markdown") : String(localized: "View Source [File Viewer 4731a3]"),
                       symbol: page.showSource ? "doc.richtext" : Theme.Icon.code)
        case .html:
            changeMode(page, title: page.showSource ? String(localized: "Preview as Web Page") : String(localized: "View Source [File Viewer 4731a3]"),
                       symbol: page.showSource ? Theme.Icon.document : Theme.Icon.code)
        case .notebook where page.notebook != nil:
            changeMode(page, title: page.showSource ? String(localized: "View as Notebook") : String(localized: "View Source [File Viewer 4731a3]"),
                       symbol: page.showSource ? Theme.Icon.document : Theme.Icon.code)
        case .table:
            changeMode(page, title: page.showSource ? String(localized: "View as Table") : page.preview != nil ? String(localized: "View Source [File Viewer 1d8406]") : String(localized: "View Source [File Viewer 4731a3]"),
                       symbol: page.showSource ? Theme.Icon.sheet : page.preview != nil ? Theme.Icon.document : Theme.Icon.code)
        case .json where page.outline != nil:
            changeMode(page, title: page.showSource ? String(localized: "View as Tree") : String(localized: "View Source [File Viewer 4731a3]"),
                       symbol: page.showSource ? "list.triangle" : Theme.Icon.code)
        default:
            EmptyView()
        }
    }

    private func changeMode(_ page: FileViewerModel, title: String, symbol: String) -> some View {
        Button { page.showSource.toggle() } label: { Label(title, systemImage: symbol) }
    }

    private var menu: some View {
        Menu {
            if layout.shows(.previewReload, at: .more, native: .more) { reloadButton }
            #if os(iOS)
            if layout.shows(.edit, at: .more, native: .more) { Section { editItem } }
            if ref.entry != nil, layout.choice(.archiveEntryDownload) == .more, let downloadEntry {
                Button(action: downloadEntry) { Label("Save to Files", systemImage: Theme.Icon.save) }
            }
            #endif
            if let page {
                if layout.shows(.viewMode, at: .more, native: .more) { modeButton(page) }
                switch page.kind {
                case .html:
                    if !page.showSource {
                        Toggle(isOn: Binding(get: { page.htmlScripts }, set: { page.htmlScripts = $0 })) {
                            Label("Allow Scripts", systemImage: Theme.Icon.code)
                        }
                        Toggle(isOn: Binding(get: { page.htmlNetwork }, set: { page.htmlNetwork = $0 })) {
                            Label("Allow Network Access", systemImage: Theme.Icon.openExternal)
                        }
                    }
                case .json:
                    if !page.showSource, let outline = page.outline {
                        Button { outline.setAll(open: false) } label: { Label("Collapse All", systemImage: Theme.Icon.shrink) }
                        if outline.canOpenAll {
                            Button { outline.setAll(open: true) } label: { Label("Expand All", systemImage: Theme.Icon.enlarge) }
                        }
                    }
                case .archive:
                    if layout.choice(.archiveFilter) == .more, let archive = page.archive, archive.offersFilter {
                        Button {
                            archiveFilterPresented.toggle()
                            if !archiveFilterPresented { archive.filter = "" }
                        } label: { Label("Filter Archive", systemImage: Theme.Icon.search) }
                    }
                    if let archive = page.archive, archive.hasFolders, !archive.filtering {
                        if !archive.expanded.isEmpty {
                            Button { archive.setAll(open: false) } label: { Label("Collapse All", systemImage: Theme.Icon.shrink) }
                                .accessibilityIdentifier("archive-collapse-all")
                        }
                        if !archive.allOpen {
                            Button { archive.setAll(open: true) } label: { Label("Expand All", systemImage: Theme.Icon.enlarge) }
                                .accessibilityIdentifier("archive-expand-all")
                        }
                    }
                default:
                    EmptyView()
                }
            }
            if let showInFiles, page?.kind != .directory {
                Section {
                    Button {
                        let shown = ref.entry != nil ? ref.path : page?.file?.path ?? ref.path
                        let full = shown.hasPrefix("/") || shown.hasPrefix("~") ? shown : ((ref.cwd ?? "") as NSString).appendingPathComponent(shown)
                        dismiss()
                        showInFiles(full)
                    } label: { Label("Show in Files Page", systemImage: Theme.Icon.folder) }
                    .accessibilityIdentifier("file-show-in-files")
                }
            }
            Button { UIPasteboard.general.string = ref.entry?.path ?? ref.path } label: { Label("Copy Path", systemImage: Theme.Icon.copy) }
            if let text = page?.text {
                Button { UIPasteboard.general.string = text } label: { Label("Copy Contents", systemImage: Theme.Icon.copy) }
                ShareLink(item: text, subject: Text(page?.file?.name ?? "")) { Label("Share", systemImage: Theme.Icon.share) }
            } else if let local = page?.localFile {
                ShareLink(item: local) { Label("Share", systemImage: Theme.Icon.share) }
            }
        } label: { ToolbarIcon(Theme.Icon.more) }
        .tint(.primary)
        .accessibilityLabel("More")
        .accessibilityIdentifier("file-menu")
    }

    /// The path, the size, and what is not shown yet: pages still on the machine, lines past the coloring caps, why
    /// a .json shows as text.
    private func meta(_ page: FileViewerModel) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            HStack(spacing: Theme.Space.sm) {
                Text(Fmt.path(page.file?.path ?? ref.path, home: model.machine(ref.machineRef)?.home)).lineLimit(1).truncationMode(.head)
                Text("·")
                Text((page.file?.size ?? 0).storageText)
                if let lang = page.language { Text("· " + lang) }
            }
            .foregroundStyle(.secondary)
            if let note = page.shownNote { Text(note).foregroundStyle(Theme.cautionText).lineLimit(2) }
        }
        .font(Theme.Font.code)
    }

    /// An image the markdown file refers to, read from the same machine.
    private func loadImageFile(_ path: String) async -> FileContent? {
        guard ref.entry == nil else { return nil } // a Markdown file in an archive: its pictures aren't files on the computer
        return try? await model.api(ref.group)?.file(machine: ref.machineID, path: path, cwd: ref.cwd)
    }

    static func symbol(for path: String) -> String {
        switch (path as NSString).pathExtension.lowercased() {
        case "md", "markdown", "txt": Theme.Icon.document
        case "png", "jpg", "jpeg", "gif", "webp", "heic": "photo"
        case "mp4", "mov", "m4v", "mpeg", "mpg", "webm", "mkv", "avi": Theme.Icon.video
        case "mp3", "m4a", "aac", "wav", "flac", "aif", "aiff", "caf", "m4b", "ogg", "opus": Theme.Icon.voiceMessage
        case "pdf": "doc.richtext"
        case "doc", "docx", "pages", "rtf": Theme.Icon.document
        case "xls", "xlsx", "numbers", "csv", "tsv": Theme.Icon.sheet
        case "ppt", "pptx": Theme.Icon.slides
        case "json", "yml", "yaml", "toml", "plist": "curlybraces"
        case "zip", "gz", "tgz", "tar", "tbz2", "tbz", "txz", "tzst", "7z", "rar", "xz", "bz2", "zst": Theme.Icon.fileArchive
        case "": path.hasSuffix("/") ? Theme.Icon.folder : Theme.Icon.file
        default: Theme.Icon.code
        }
    }
}

/// A Markdown file rendered, a piece at a time in a lazy stack (`MarkdownChunks`), with the chat's look
/// (`.persona`: fitted tables, links that end where `Links` says) and colored code fences. No text selection: it made
/// opening 40 % slower and scrolling hitch more (docs/apple/ios.md「File viewer」); the source view copies lines.
private struct MarkdownFile: View {
    var page: FileViewerModel
    var home: String?
    var loadImage: (String) async -> FileContent?
    @State private var position = ScrollPosition(edge: .top)
    @State private var offset: CGFloat = 0
    @State private var scroller: AutoScroller?

    var body: some View {
        if let chunks = page.chunks {
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 0) {
                    Text(Fmt.path(page.file?.path ?? "", home: home))
                        .font(Theme.Font.code).foregroundStyle(.secondary).lineLimit(1).truncationMode(.head)
                        .padding(.bottom, Theme.Space.m)
                    ForEach(chunks) { c in
                        Markdown(c.content, imageBaseURL: page.baseURL)
                            .markdownTheme(.persona)
                            .readingContent()
                            .markdownCodeSyntaxHighlighter(PersonaCodeHighlighter())
                            .markdownImageProvider(MachineImageProvider(load: loadImage))
                            .onAppear { if c.id == 0 { page.shown() } }
                    }
                    if page.next > 0 {
                        Button { Task { await page.loadMore() } } label: {
                            Label(page.loadingMore ? String(localized: "Loading… [File Viewer 86b6d0]") : String(localized: "Read More"), systemImage: "arrow.down.doc").lineLimit(1)
                        }
                        .themedButton()
                        .disabled(page.loadingMore)
                        .padding(.top, Theme.Space.l)
                    }
                }
                .padding(Theme.Space.l)
            }
            .scrollPosition($position)
            .onScrollGeometryChange(for: CGFloat.self, of: { $0.contentOffset.y }) { _, y in
                offset = y
                FrameMeter.shared.noteScroll()
            }
            .onAppear(perform: autoScroll)
            .accessibilityIdentifier("file-markdown")
        } else {
            ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    /// The measurements' steady scroll (`AutoScroller`, DEBUG flags only).
    private func autoScroll() {
        guard AutoScroller.on, scroller == nil else { return }
        final class Target { var y: CGFloat = 0 }
        let target = Target()
        let s = AutoScroller { dy in
            target.y = max(0, target.y + dy)
            position.scrollTo(y: target.y)
        }
        scroller = s
        s.start()
    }
}

/// Loading and preparing one file for `FileViewer` (MVVM: the page only shows this): picks how to show it, makes
/// the code document, the JSON outline or the Markdown pieces off the main thread, and fetches further pages.
@MainActor @Observable
final class FileViewerModel {
    enum Kind { case directory, empty, markdown, json, code, image, pdf, video, audio, quickLook, table, notebook, html, binary, archive }

    /// An archive file's download under way, for the page's progress bar.
    struct Progress: Equatable {
        var done: Int64
        var total: Int64
    }

    let ref: FileRef
    @ObservationIgnored private let api: APIClient?
    /// Ask for binary files without their bytes and download them (the hub has `file_stream`).
    @ObservationIgnored private let stream: Bool
    /// Open archives as their contents (the hub has `file_archive`, #23801).
    @ObservationIgnored private let archives: Bool
    /// The archive's list (`kind == .archive`).
    private(set) var archive: ArchiveBrowserModel?
    /// A file in an archive (`ref.entry`): its bytes on this device once downloaded, the download's progress until then,
    /// why it could not be opened, and that it is too large to read as text here.
    private(set) var entryFile: URL?
    private(set) var entryProgress: Progress?
    private(set) var entryProblem: ArchiveProblem?
    private(set) var entryTooLarge = false
    /// Decoded once when a PDF arrives so SwiftUI redraws never re-parse PDF bytes in `body` (P4).
    private(set) var pdfDocument: PDFDocument?
    /// Encoded image bytes for zoom and Save. The sheet only draws a downsampled copy.
    private(set) var imageBytes: Data?
    private(set) var imagePreview: UIImage?
    private(set) var file: FileContent?
    private(set) var error: String?
    /// The hub said the file, or a folder above it, is not on the computer (404 not_found, #18227): the page says it is
    /// gone and where it was, not the hub's words.
    private(set) var missing = false
    private(set) var kind: Kind = .code
    private(set) var video: VideoFileModel?
    private(set) var preview: QuickLookFileModel?
    private(set) var audio: AudioFileModel?
    /// CSV / TSV / xlsx as a table (`TableFileView`); an xlsx also has `preview`, the menu's QuickLook.
    private(set) var table: TableFileModel?
    /// An .ipynb read and parsed (`NotebookFileView`); nil while it loads or when it cannot be read (then the text).
    private(set) var notebook: Notebook?
    /// An .html preview's switches (the ⋯ menu): both off until the user turns them on for this file, then kept for it on
    /// this device (`HTMLPreviewChoices`, #38241), so Refresh and opening it again show it as it was left.
    var htmlScripts = false { didSet { keepHTMLChoice() } }
    var htmlNetwork = false { didSet { keepHTMLChoice() } }
    /// Set while the kept choice is put back, which is not a new choice to keep.
    @ObservationIgnored private var restoringHTML = false
    /// The source as text (code, Markdown's source, JSON before its outline or when it is not JSON).
    private(set) var code: CodeFileSource?
    private(set) var outline: JSONOutlineSource?
    private(set) var chunks: [MarkdownChunk]?
    var showSource = false
    /// The line asked for (0-based), scrolled to and marked in the source.
    private(set) var focusLine: Int?
    /// Where the next page starts; 0: none.
    private(set) var next: Int64 = 0
    private(set) var loadingMore = false
    private(set) var language: String?
    /// What is not shown yet (pages on the machine, why a .json shows as text).
    private(set) var note: String?
    /// The "read so far" note last shown, to clear it once reading is done.
    @ObservationIgnored private var progressNote: String?
    /// Lines past the coloring caps: only said where the text itself shows (not over a JSON outline).
    private(set) var colorNote: String?

    var shownNote: String? {
        let parts = [note, shownSource === code ? colorNote : nil].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: String(localized: "; ", comment: "Separator between two notes about a file"))
    }
    /// Bumped when the shown source is a new one.
    private(set) var version = 0
    @ObservationIgnored private var text_: [String] = []
    @ObservationIgnored private let perf: FilePerf

    /// JSON is read whole (up to this) before it is parsed into an outline.
    static let maxJSONBytes: Int64 = 24 << 20

    init(ref: FileRef, api: APIClient?, stream: Bool = false, archives: Bool = false) {
        self.ref = ref
        self.api = api
        self.stream = stream
        self.archives = archives
        perf = FilePerf(ref.path)
    }

    /// The page is gone: a file from an archive leaves this device.
    func close() {
        MachineFileDownload.remove(entryFile)
        entryFile = nil
    }

    var text: String? { text_.isEmpty ? nil : text_.joined() }
    /// A file on the same machine by its absolute path (an HTML page's pictures and style sheets, `HTMLResources`, and
    /// what its script asks for, `HTMLPageServer`), up to `HTMLResources.maxFileBytes`.
    var fetch: HTMLResources.Fetch {
        let api = api, machine = ref.machineID, cwd = ref.cwd, inArchive = ref.entry != nil
        // A page from an archive: what it refers to is in the archive, not on the computer.
        return { path in
            inArchive ? nil : try? await api?.fileBytes(machine: machine, path: path, cwd: cwd, maxBytes: HTMLResources.maxFileBytes)
        }
    }

    /// The .html preview's switches changed (the ⋯ menu): kept for this file.
    private func keepHTMLChoice() {
        guard !restoringHTML, let htmlKey else { return }
        HTMLPreviewChoices.shared.set(.init(scripts: htmlScripts, network: htmlNetwork), for: htmlKey)
    }

    /// The file the switches are kept for: its full path, so the same file from another session's folder is the same. A
    /// page in an archive: `file.path` is its path inside the archive, so the archive's own path names the file.
    private var htmlKey: String? {
        guard kind == .html, let path = file?.path else { return nil }
        return HTMLPreviewChoices.file(group: ref.group, machine: ref.machineID, path: ref.entry?.archive ?? path, entry: ref.entry?.path)
    }

    /// The file as downloaded for its player or QuickLook, to share.
    var localFile: URL? { preview?.localURL ?? video?.localURL ?? audio?.localURL ?? entryFile }

    var shownSource: CodeLineSource? {
        if kind == .json, !showSource, let outline { return outline }
        return code
    }

    var baseURL: URL { URL(fileURLWithPath: ((file?.path ?? ref.path) as NSString).deletingLastPathComponent, isDirectory: true) }

    func load() async {
        guard let api else { return }
        if let entry = ref.entry {
            await loadEntry(entry, api: api)
            return
        }
        // An archive is listed while the file is described, so its contents come with no extra wait (#23801).
        let eagerArchive = archives && ArchiveFileType.matches((ref.path as NSString).lastPathComponent)
        async let listed = Self.listArchive(api, ref, wanted: eagerArchive)
        var f: FileContent
        do {
            f = try await api.file(machine: ref.machineID, path: ref.path, cwd: ref.cwd, stream: stream)
        } catch {
            failed(error)
            return
        }
        perf.mark("fetched", bytes: f.text?.utf8.count ?? 0)
        file = f
        next = f.next ?? 0
        guard !f.isDir else {
            kind = .directory
            return
        }
        // The node omits an empty `text` field. Size, not a missing field or the extension, identifies an empty file.
        if f.size == 0, (f.text ?? "").isEmpty, (f.data ?? "").isEmpty {
            kind = .empty
            text_ = [""]
            next = 0
            return
        }
        if archives, ArchiveFileType.matches(f.name) || ArchiveFileType.matches((ref.path as NSString).lastPathComponent) {
            let browser = ArchiveBrowserModel(ref: ref)
            archive = browser
            kind = .archive
            let result = eagerArchive ? await listed : await Self.listArchive(api, ref, wanted: true)
            switch result {
            case .success(let listing)?:
                await browser.show(listing)
                return
            case .failure(let error)?:
                if error.isCancellation { return }
                if let problem = ArchiveProblem.of(error, listing: true) {
                    browser.fail(problem)
                    return
                }
            case nil:
                break
            }
            // The hub or the computer can't list archives (an older node or hub): the archive to download, as before.
            archive = nil
            kind = .binary
            return
        }
        do {
            f = try await resolveText(f, api: api)
        } catch {
            file = nil
            failed(error)
            return
        }
        file = f
        next = f.next ?? 0
        await present(f, api: api)
    }

    /// Picks how to show a file read (or a file from an archive) and prepares it.
    private func present(_ f: FileContent, api: APIClient) async {
        if f.text == nil, TableFileType.isWorkbook(f.name) {
            kind = .table
            table = TableFileModel(ref: ref, file: f, api: api)
            preview = QuickLookFileModel(ref: ref, file: f, api: api)
            return
        }
        if QuickLookFileType.matches(name: f.name, text: f.text) {
            kind = .quickLook
            preview = QuickLookFileModel(ref: ref, file: f, api: api)
            return
        }
        if f.text == nil, AudioFileType.matches(name: f.name, mime: f.mime) {
            kind = .audio
            audio = AudioFileModel(ref: ref, file: f, api: api)
            return
        }
        if f.text == nil, VideoFileType.matches(name: f.name, mime: f.mime) {
            kind = .video
            video = VideoFileModel(ref: ref, file: f, api: api)
            return
        }
        guard let text = f.text else {
            let mime = f.mediaType
            kind = mime.hasPrefix("image/") ? .image : mime == "application/pdf" ? .pdf : .binary
            if kind == .image || kind == .pdf { await loadMedia(f, api: api) }
            return
        }
        text_ = [text]
        let firstLine = text.prefix(200).split(separator: "\n", maxSplits: 1).first.map(String.init)
        let ext = (f.name as NSString).pathExtension.lowercased()
        let lang = SyntaxLanguage.detect(name: f.name, firstLine: firstLine)
            ?? ((f.mime ?? "").contains("json") ? .json : nil)
        language = lang?.id
        kind = lang?.id == "markdown" && ext != "" ? .markdown : lang?.id == "json" && !["jsonl", "ndjson"].contains(ext) ? .json : .code
        if TableFileType.isDelimited(f.name) {
            kind = .table
            table = TableFileModel(ref: ref, file: f, api: api)
        }
        if ext == "ipynb" { kind = .notebook }
        if ext == "html" || ext == "htm" {
            kind = .html
            let kept = htmlKey.map(HTMLPreviewChoices.shared.choice(for:)) ?? .off
            restoringHTML = true
            (htmlScripts, htmlNetwork) = (kept.scripts, kept.network)
            restoringHTML = false
        }
        let doc = await Task.detached(priority: .userInitiated) { CodeDocument(text: text, language: lang) }.value
        setCode(CodeFileSource(doc))
        if let line = ref.line, line > 0 { await goTo(line) }
        switch kind {
        case .markdown: await renderMarkdown()
        case .json: await buildOutline()
        case .notebook: await buildNotebook()
        default: break
        }
        if f.truncated, f.next == nil { note = String(localized: "File too large; showing the first \(Int64(text.utf8.count).storageText)") }
    }

    /// The archive's listing when one is wanted; a failure is kept for the page to explain (or fall back on).
    nonisolated private static func listArchive(_ api: APIClient, _ ref: FileRef, wanted: Bool) async -> Result<ArchiveListing, any Error>? {
        guard wanted else { return nil }
        do {
            return .success(try await api.archiveListing(machine: ref.machineID, path: ref.path, cwd: ref.cwd))
        } catch {
            return .failure(error)
        }
    }

    /// A file in an archive (#23801): Office, iWork, video and audio go to their players, which download the entry
    /// themselves; a picture, a PDF or anything that may be text is downloaded here (up to `textPreviewMax` for text) and
    /// shown as a file on the computer would be. Its copy stays on this device for Download and Share until the page goes.
    private func loadEntry(_ entry: ArchiveEntryRef, api: APIClient) async {
        var f = FileContent(path: entry.path, name: entry.name, size: entry.size, mime: entry.mime, text: nil, data: nil,
                            truncated: false, isDir: false, revision: entry.revision)
        let kind = ArchiveEntryKind.of(name: entry.name, mime: entry.mime)
        switch kind {
        case .quickLook:
            file = f
            self.kind = .quickLook
            preview = QuickLookFileModel(ref: ref, file: f, api: api)
            return
        case .audio:
            file = f
            self.kind = .audio
            audio = AudioFileModel(ref: ref, file: f, api: api)
            return
        case .textOrBinary where entry.sizeKnown && entry.size > ArchiveEntryKind.textPreviewMax:
            file = f
            self.kind = .binary
            entryTooLarge = true
            return
        case .image, .pdf, .textOrBinary:
            break
        }
        entryProgress = Progress(done: 0, total: entry.sizeKnown ? entry.size : 0)
        defer { entryProgress = nil }
        do {
            let url = try await MachineFileDownload.fetch(ref, path: ref.path, name: entry.name, api: api, prefix: "persona-entry-") { [weak self] done, total in
                self?.entryProgress = Progress(done: done, total: total > 0 ? total : (entry.sizeKnown ? entry.size : 0))
            }
            entryFile = url
            let bytes = try await Task.detached(priority: .userInitiated) { try Data(contentsOf: url) }.value
            try Task.checkCancellation()
            f.size = Int64(bytes.count)
            if bytes.isEmpty {
                file = f
                self.kind = .empty
                text_ = [""]
                return
            }
            switch kind {
            case .image:
                f.mime = ArchiveEntryKind.mime(name: entry.name, listed: entry.mime, kind: kind)
                await setImage(bytes)
                try Task.checkCancellation()
                file = f
                self.kind = .image
                return
            case .pdf:
                f.mime = ArchiveEntryKind.mime(name: entry.name, listed: entry.mime, kind: kind)
                pdfDocument = PDFDocument(data: bytes)
                if pdfDocument == nil {
                    file = f
                    self.kind = .binary
                    return
                }
                file = f
                self.kind = .pdf
                return
            default:
                if f.size > ArchiveEntryKind.textPreviewMax {
                    entryTooLarge = true
                } else {
                    f.text = await Task.detached(priority: .userInitiated) { FileContent.plainText(bytes) }.value
                    try Task.checkCancellation()
                }
                if f.text == nil {
                    file = f
                    self.kind = .binary
                    return
                }
            }
        } catch {
            if error.isCancellation {
                close()
                return
            }
            entryProblem = ArchiveProblem.of(error, listing: false) ?? .failed(listing: false, detail: error.shown)
            return
        }
        file = f
        await present(f, api: api)
    }

    /// Keep binary-only streaming for known viewers. Unknown streamed files get the bounded preview page for UTF-8
    /// sniffing, rather than downloading a potentially huge binary just to decide whether it is text.
    private func resolveText(_ original: FileContent, api: APIClient) async throws -> FileContent {
        guard original.text == nil else { return original }
        var f = original
        let mime = f.mediaType
        let textMIME = mime.hasPrefix("text/")
        // An explicit media type keeps its dedicated viewer; text/* still overrides a media-looking filename.
        if mime.hasPrefix("image/") || mime.hasPrefix("video/") || mime.hasPrefix("audio/") || mime == "application/pdf" {
            return f
        }
        if f.data == nil, f.stream == true, !textMIME,
           !QuickLookFileType.matches(name: f.name, text: nil),
           !AudioFileType.matches(name: f.name, mime: f.mime), !VideoFileType.matches(name: f.name, mime: f.mime) {
            f = try await api.file(machine: ref.machineID, path: ref.path, cwd: ref.cwd, stream: false)
        }
        if f.text == nil, f.data == nil, textMIME {
            file = nil // immediate loading feedback while getting the payload
            // A large text file still uses the node's paged preview, not an unbounded download.
            if f.size > Self.maxTextFallbackBytes {
                f = try await api.file(machine: ref.machineID, path: ref.path, cwd: ref.cwd, stream: false)
            } else {
                let bytes = try await api.fileBytes(machine: ref.machineID, path: f.path, cwd: ref.cwd)
                f.text = await Task.detached(priority: .userInitiated) { String(decoding: bytes, as: UTF8.self) }.value
            }
        }
        let payload = f
        f.text = await Task.detached(priority: .userInitiated) { payload.decodedText() }.value
        return f
    }

    private static let maxTextFallbackBytes: Int64 = 2 << 20

    private func failed(_ error: Error) {
        self.error = error.shown
        missing = (error as? APIError).map { $0.status == 404 && $0.code == "not_found" } ?? false
    }

    /// Opened at a line (a message's `path:12`): the source, read up to that line, with the line marked. Rendered
    /// Markdown, a JSON outline, a table have no lines to go to.
    private func goTo(_ line: Int) async {
        showSource = true
        var pages = 0
        while next > 0, (code?.lineCount ?? 0) < line, pages < 8 {
            let before = next
            await loadMore()
            pages += 1
            if next == before { break }
        }
        if let n = code?.lineCount, n > 0 { focusLine = min(line, n) - 1 }
    }

    /// Keep the download binary. Older hubs still supply Base64 in the file response.
    private func loadMedia(_ f: FileContent, api: APIClient) async {
        file = nil
        do {
            let bytes: Data?
            if f.stream == true {
                bytes = try await api.fileBytes(machine: ref.machineID, path: f.path, cwd: ref.cwd)
            } else if let encoded = f.data {
                bytes = await Task.detached(priority: .userInitiated) { Data(base64Encoded: encoded) }.value
            } else {
                bytes = nil
            }
            try Task.checkCancellation()
            if let bytes {
                if kind == .image {
                    await setImage(bytes)
                } else {
                    pdfDocument = PDFDocument(data: bytes)
                }
            }
            try Task.checkCancellation()
            var whole = f
            whole.data = nil
            whole.truncated = f.stream != true && f.truncated
            file = whole
        } catch {
            if !error.isCancellation { failed(error) }
        }
    }

    private func setImage(_ bytes: Data) async {
        let preview = await ChatImageLoader.decode(bytes, side: 900)
        guard !Task.isCancelled else { return }
        imageBytes = bytes
        imagePreview = preview
    }

    private func setCode(_ source: CodeFileSource) {
        code = source
        source.onColored = { [weak self, weak source] in
            guard let self, let source else { return }
            self.perf.mark("colored", bytes: 0)
            self.colorNote = source.doc.capped ? String(localized: "Only the first \(source.doc.highlightedLines) lines are highlighted; the rest is plain text") : nil
        }
        version += 1
        updateNote()
    }

    private func updateNote() {
        guard let f = file else { return }
        if next > 0 {
            let read = next.storageText
            let all = f.size.storageText
            note = kind == .json ? String(localized: "Read \(read) of \(all), reading the whole file…") : String(localized: "Read \(read) of \(all); scroll down to read more")
            progressNote = note
        } else if note != nil, note == progressNote {
            note = nil
        }
    }

    /// The first content is on screen (the code view's first lines, or the first Markdown piece).
    func shown() { perf.mark("shown", bytes: 0) }

    /// The next page, appended (code), re-cut (Markdown).
    func loadMore() async {
        guard next > 0, !loadingMore, let api else { return }
        loadingMore = true
        defer { loadingMore = false }
        guard let f = try? await api.file(machine: ref.machineID, path: ref.path, cwd: ref.cwd, offset: next), let t = f.text else { return }
        text_.append(t)
        next = f.next ?? 0
        code?.append(t)
        if kind == .markdown { await renderMarkdown() }
        updateNote()
    }

    private func renderMarkdown() async {
        let text = text_.joined()
        chunks = await Task.detached(priority: .userInitiated) {
            MarkdownChunks.split(SingleTildeEscape.apply(Links.markdown(MathMarkdown.rewrite(MarkdownHTML.simplify(text))))).enumerated().map {
                MarkdownChunk(id: $0.offset, content: MarkdownContent($0.element))
            }
        }.value
    }

    /// The rest of the file, up to maxJSONBytes (JSON and notebooks are parsed whole).
    private func readAll() async {
        while next > 0, next < Self.maxJSONBytes {
            let before = next
            await loadMore()
            if next == before { break }
        }
    }

    /// A notebook is read to the end and parsed; until then (and when it cannot be read) the text.
    private func buildNotebook() async {
        await readAll()
        let data = Data(text_.joined().utf8)
        let parsed = await Task.detached(priority: .userInitiated) { Result { try Notebook(data: data) } }.value
        switch parsed {
        case .success(let n): notebook = n
        case .failure(let e): note = next > 0 ? String(localized: "File too large; showing as text") : e.localizedDescription
        }
    }

    /// JSON is read to the end (up to maxJSONBytes) and parsed; until then (and when it is not valid JSON) the text.
    private func buildOutline() async {
        await readAll()
        let text = text_.joined()
        let parsed = await Task.detached(priority: .userInitiated) { () -> Result<JSONOutline, Error> in
            Result { try JSONOutline(text: text) }
        }.value
        switch parsed {
        case .success(let o):
            outline = JSONOutlineSource(o)
            if AutoScroller.on { outline?.openBiggest() }
            version += 1
            perf.mark("outline", bytes: o.bytes.count)
        case .failure(let e):
            let why = (e as? JSONOutline.ParseError).map { String(localized: "\($0.message) (byte \($0.offset))") } ?? e.localizedDescription
            note = next > 0 ? String(localized: "File too large; showing as text") : String(localized: "Not valid JSON, showing as text: \(why)")
        }
    }
}

struct PDFKitView: UIViewRepresentable {
    var document: PDFDocument
    func makeUIView(context: Context) -> PDFView {
        let v = PDFView()
        v.autoScales = true
        v.document = document
        return v
    }
    func updateUIView(_ v: PDFView, context: Context) {}
}

/// Images in a markdown file on a computer: relative paths load from that machine, web URLs as usual.
struct MachineImageProvider: ImageProvider {
    var load: (String) async -> FileContent?

    func makeImage(url: URL?) -> some View {
        if let url, url.isFileURL {
            MachineMarkdownImage(path: url.path, load: load)
        } else {
            DefaultImageProvider.default.makeImage(url: url)
        }
    }
}

struct MachineMarkdownImage: View {
    var path: String
    var load: (String) async -> FileContent?
    @State private var payload: ImagePayload?
    @State private var failed = false

    var body: some View {
        Group {
            if let payload {
                Base64Image(payload: payload)
            } else if failed {
                // SVG and anything else that is not a bitmap: say what is there instead of a blank.
                Label((path as NSString).lastPathComponent, systemImage: Theme.Icon.photo)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.vertical, Theme.Space.sm)
                    .background(Color.primary.opacity(0.05), in: .capsule)
            } else {
                RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous).fill(Color.primary.opacity(0.05))
                    .scaledFrame(height: Theme.Size.box120)
                    .overlay { ProgressView() }
            }
        }
        .task(id: path) {
            guard payload == nil else { return }
            if let f = await load(path), let data = f.data, let mime = f.mime, mime.hasPrefix("image/"), mime != "image/svg+xml" {
                payload = ImagePayload(mime: mime, data: data)
            } else {
                failed = true
            }
        }
    }
}

extension HTMLPreviewChoices {
    /// This device's choices (`-forgetHTMLPreviewChoices YES` in a debug build: none, for UI tests that start clean).
    @MainActor static let shared: HTMLPreviewChoices = {
        let choices = HTMLPreviewChoices(defaults: .standard)
        #if DEBUG
        if UserDefaults.standard.bool(forKey: "forgetHTMLPreviewChoices") { choices.forgetAll() }
        #endif
        return choices
    }()
}
