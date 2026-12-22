#if os(iOS)
import PersonaWire
import PersonalTodos
import SwiftUI
import TasksKernel

/// Navigation route value for opening a Personal To-do directly by `PersonalTodoID`.
nonisolated struct PersonalTodoDetailRoute: Hashable, Identifiable, Sendable {
    let itemID: PersonalTodoID

    var id: String { itemID.rawValue }
}

/// Independent SwiftUI slice for Personal To-dos (`PersonalTodosStore`).
/// Keeps Personal To-dos state strictly isolated from Core Tasks, while supporting
/// CRUD, scheduling, server-projected calendar, and one-tap delegation to Core `TaskAddress`.
struct PersonalTodosView: View {
    let store: PersonalTodosStore
    let session: TasksKernelSession
    let openDetail: (PersonalTodoID) -> Void
    let showCoreTask: (TaskAddress) -> Void
    @Binding var showCreate: Bool

    /// List or Calendar, and the calendar's level: the To-dos page's own choices (#24892), so the calendar picked there
    /// is the one here.
    @StoredValue("todos.view") private var viewMode = TodosViewMode.list
    @StoredValue("todos.calendar.mode") private var calendarMode = TodoCalendarMode.day
    /// The filter and the calendar's day as this device last left them (#24893: the page reopens where it was).
    @StoredValue("personalTodos.filter") private var filter = PersonalTodoFilter.active
    @StoredValue("personalTodos.calendar.day") private var calendarDay = ""
    /// When the page opened: the calendar's today, one value so the calendar sees it unchanged until moved.
    @State private var openedAt = Date()
    /// The list's search (#24893): kept on this page only, never saved, gone when the page goes.
    @State private var query = ""
    /// The page's "+" in the calendar: New To-Do due on the day shown (`TodoCalendarView.newToDo`).
    @State private var calendarAdds = 0
    @State private var deletingItem: PersonalTodoItem? = nil

    var body: some View {
        VStack(spacing: Theme.Space.flush) {
            TodosModeBar(view: $viewMode, mode: $calendarMode)

            if viewMode == .calendar {
                PersonalTodosCalendar(
                    session: session,
                    store: store,
                    mode: $calendarMode,
                    anchor: calendarAnchor,
                    newToDo: calendarAdds,
                    openDetail: openDetail,
                    showList: { viewMode = .list }
                )
            } else {
                PersonalTodosFilterStrip(store: store, filter: $filter)
                    .padding(.horizontal, Theme.Space.page)
                    .padding(.bottom, Theme.Space.s)
                // The list's alone, as on the web: the calendar has no search, as To-dos' calendar has none.
                listContent
                    .pageSearchable(text: $query, placement: TodoListView.searchPlacement,
                                    prompt: String(localized: "Search Personal To-dos [Tasks Kernel]"))
            }
        }
        // the calendar's "+" makes one due on the day shown, over a day's card when one is up (the calendar's sheet)
        .sheet(isPresented: Binding(get: { showCreate && viewMode == .list }, set: { showCreate = $0 })) {
            PersonalTodoEditorSheet(mode: .create, session: session)
        }
        .onChange(of: showCreate) { _, asked in
            guard asked, viewMode == .calendar else { return }
            showCreate = false
            calendarAdds += 1
        }
        #if DEBUG
        // `-searchPersonalTodos <words>`: the list opens searched (screenshots).
        .onAppear { if let words = UserDefaults.standard.string(forKey: "searchPersonalTodos") { query = words } }
        #endif
        .accessibleConfirmationDialog(
            String(localized: "Delete Personal To-Do [Tasks Kernel]"),
            isPresented: Binding(
                get: { deletingItem != nil },
                set: { if !$0 { deletingItem = nil } }
            ),
            titleVisibility: .visible,
            hasCancel: true,
            presenting: deletingItem
        ) { item in
            Button(String(localized: "Delete [Tasks Kernel]"), role: .destructive) {
                Task { await deleteItem(item) }
            }
            .accessibilityIdentifier("tasksKernel.personal.delete.confirm")
            Button(String(localized: "Cancel [Tasks Kernel]"), role: .cancel) {}
        } message: { _ in
            Text("Delete this personal to-do? Any delegated tasks remain intact. [Tasks Kernel]")
        }
    }

    /// The calendar's day as `calendarDay` keeps it: today (`openedAt`) when none is kept or it is today, else that day.
    private var calendarAnchor: Binding<Date> {
        Binding(
            get: {
                guard let day = TasksKernelFormat.storedDay(calendarDay), !Calendar.current.isDate(day, inSameDayAs: openedAt) else {
                    return openedAt
                }
                return day
            },
            set: { calendarDay = TasksKernelFormat.storedDay($0) }
        )
    }

    @ViewBuilder
    private var listContent: some View {
        switch store.list {
        case .idle:
            loadingView
        case .loading(let previous):
            if let previous {
                itemsList(previous, error: nil)
            } else {
                loadingView
            }
        case .loaded(let items):
            itemsList(items, error: nil)
        case .failed(let error, let previous):
            if let previous {
                itemsList(previous, error: error)
            } else {
                ScrollView {
                    EmptyStateView(
                        symbol: Theme.Icon.error,
                        title: String(localized: "Couldn't Load Personal To-dos [Tasks Kernel]"),
                        message: TasksKernelFormat.errorMessage(error),
                        action: (title: String(localized: "Retry [Tasks Kernel]"), run: {
                            Task { await store.send(.refresh) }
                        }),
                        tint: Theme.caution
                    )
                    .padding(Theme.Space.xl)
                }
                .themedGroupedPage()
                .refreshable { await store.send(.refresh) }
                .accessibilityIdentifier("tasksKernel.personal.error")
            }
        }
    }

    private var loadingView: some View {
        VStack(spacing: Theme.Space.m) {
            RowProgress()
            Text("Loading personal to-dos… [Tasks Kernel]")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .themedGroupedPage()
        .accessibilityIdentifier("tasksKernel.personal.loading")
    }

    private func itemsList(_ allItems: [PersonalTodoItem], error: (any Error)?) -> some View {
        // Searched within the filter shown; the filters' counts stay whole, as on the To-dos page.
        let words = TodoSearch.words(query)
        let visible = TasksKernelFormat.filteredPersonalItems(allItems, filter: filter)
            .filter { TasksKernelFormat.personalItem($0, matches: words) }
        // Active in the module's due buckets when it sends them; a list they leave nothing of stays plain.
        let sections = filter == .active ? store.due.flatMap {
            let drawn = TasksKernelFormat.personalDueSections($0, shown: visible, narrowed: !words.isEmpty)
            return drawn.isEmpty ? nil : drawn
        } : nil
        return List {
            if let error {
                Section {
                    NoticeBanner(text: TasksKernelFormat.errorMessage(error), tone: .danger, symbol: Theme.Icon.error) {
                        Button(String(localized: "Retry [Tasks Kernel]")) {
                            Task { await store.send(.refresh) }
                        }
                    }
                    .listRowInsets(EdgeInsets())
                    .listRowBackground(Color.clear)
                }
            }

            if visible.isEmpty, !words.isEmpty {
                Section {
                    EmptyStateView(
                        symbol: Theme.Icon.search,
                        title: String(localized: "No Results for “\(words)”"),
                        message: String(localized: "Searched titles, notes, sections and checklists in \(filter.title) only. [Tasks Kernel]"),
                        action: (title: String(localized: "Clear Search"), run: { query = "" })
                    )
                    .frame(maxWidth: .infinity)
                    .padding(.vertical, Theme.Space.xl)
                    .listRowBackground(Color.clear)
                    .accessibilityIdentifier("tasksKernel.personal.searchEmpty")
                }
            } else if visible.isEmpty {
                Section {
                    EmptyStateView(
                        symbol: emptySymbol,
                        title: emptyTitle,
                        message: emptyMessage,
                        action: filter == .active
                            ? (title: String(localized: "New Personal To-Do [Tasks Kernel]"), run: { showCreate = true })
                            : nil
                    )
                    .frame(maxWidth: .infinity)
                    .padding(.vertical, Theme.Space.xl)
                    .listRowBackground(Color.clear)
                    .accessibilityIdentifier("tasksKernel.personal.empty")
                }
            } else {
                if let sections {
                    // Active by when it is due (#24893): the module's buckets, in its order, with no bucketing here.
                    ForEach(sections) { section in
                        Section {
                            ForEach(section.items, id: \.id) { item in
                                itemRow(item, overdue: section.key == .overdue)
                            }
                        } header: {
                            TodoDueHeader(key: section.key, count: section.count)
                        }
                    }
                } else {
                    Section {
                        ForEach(visible, id: \.id) { item in
                            itemRow(item)
                        }
                    }
                }
            }
        }
        .themedPage()
        .contentMargins(.top, Theme.Space.xs, for: .scrollContent)
        .refreshable { await store.send(.refresh) }
        // The buckets move at the module's next boundary: read the list again then, independently of whether any
        // due section currently has rows (such as an all-Someday Active list waiting for a snoozed item to wake up).
        .todoDueBoundaryRead(TasksKernelFormat.personalDueBoundary(store.due)) { await store.send(.refresh) }
        .accessibilityIdentifier("tasksKernel.personal.list")
    }

    /// One row of the list with its swipes and menu; `overdue` draws its due date in the overdue red (#24893, the
    /// module's overdue bucket, as the To-dos page draws an overdue to-do's date).
    @ViewBuilder
    private func itemRow(_ item: PersonalTodoItem, overdue: Bool = false) -> some View {
        PersonalTodoRow(
            item: item,
            overdue: overdue,
            onToggleDone: {
                Task { await toggleDone(item) }
            },
            onOpen: {
                Haptics.tap()
                openDetail(item.id)
            }
        )
        .themedRow()
        .swipeActions(edge: .trailing, allowsFullSwipe: false) {
            if item.scheduleOnly != true {
                Button(role: .destructive) {
                    deletingItem = item
                } label: {
                    Label(String(localized: "Delete [Tasks Kernel]"), systemImage: Theme.Icon.delete)
                }
            }
            if item.doneAt == nil {
                let isSomeday = TasksKernelFormat.isPersonalSomeday(item)
                Button {
                    Task { await toggleSomeday(item, someday: !isSomeday) }
                } label: {
                    Label(
                        isSomeday
                            ? String(localized: "Move to Active [Tasks Kernel]")
                            : String(localized: "Someday [Tasks Kernel]"),
                        systemImage: isSomeday ? Theme.Icon.restoreShelved : Theme.Icon.someday
                    )
                }
                .tint(Theme.somedayTint)
            }
        }
        .swipeActions(edge: .leading, allowsFullSwipe: true) {
            if item.scheduleOnly != true {
                Button {
                    Task { await toggleDone(item) }
                } label: {
                    Label(
                        item.doneAt == nil
                            ? String(localized: "Done [Tasks Kernel]")
                            : String(localized: "Reopen [Tasks Kernel]"),
                        systemImage: Theme.Icon.done
                    )
                }
                .tint(Theme.positive)
            }
        }
        .contextMenu {
            if item.scheduleOnly != true {
                Button {
                    Task { await toggleDone(item) }
                } label: {
                    Label(
                        item.doneAt == nil
                            ? String(localized: "Mark Done [Tasks Kernel]")
                            : String(localized: "Reopen [Tasks Kernel]"),
                        systemImage: Theme.Icon.done
                    )
                }
            }
            if session.coreAccess.canRead {
                Button {
                    Task { await delegateItem(item) }
                } label: {
                    Label(String(localized: "Delegate to Assistant [Tasks Kernel]"), systemImage: Theme.Icon.routeToTask)
                }
            }
            let isSomeday = TasksKernelFormat.isPersonalSomeday(item)
            if item.doneAt == nil {
                Button {
                    Task { await toggleSomeday(item, someday: !isSomeday) }
                } label: {
                    Label(
                        isSomeday
                            ? String(localized: "Move to Active [Tasks Kernel]")
                            : String(localized: "Move to Someday [Tasks Kernel]"),
                        systemImage: isSomeday ? Theme.Icon.restoreShelved : Theme.Icon.someday
                    )
                }
            }
            if item.scheduleOnly != true {
                Divider()
                Button(role: .destructive) {
                    deletingItem = item
                } label: {
                    Label(String(localized: "Delete [Tasks Kernel]"), systemImage: Theme.Icon.delete)
                }
            }
        }
        .accessibilityIdentifier("tasksKernel.personal.row.\(item.id.rawValue)")
    }

    private var emptySymbol: String {
        switch filter {
        case .active: Theme.Icon.todo
        case .someday: Theme.Icon.someday
        case .done: Theme.Icon.success
        }
    }

    private var emptyTitle: String {
        switch filter {
        case .active: String(localized: "No Personal To-dos [Tasks Kernel]")
        case .someday: String(localized: "Nothing in Someday [Tasks Kernel]")
        case .done: String(localized: "No Completed Items [Tasks Kernel]")
        }
    }

    private var emptyMessage: String {
        switch filter {
        case .active: String(localized: "Keep personal reminders and checklists here, separate from assistant tasks. [Tasks Kernel]")
        case .someday: String(localized: "Items set aside for later appear here. [Tasks Kernel]")
        case .done: String(localized: "Finished personal items appear here. [Tasks Kernel]")
        }
    }

    private func toggleDone(_ item: PersonalTodoItem) async {
        guard item.scheduleOnly != true else { return }
        Haptics.tap()
        do {
            _ = try await session.togglePersonalTodoDone(item)
        } catch {
            session.showToast(Toast(TasksKernelFormat.errorMessage(error), style: .error))
        }
    }

    private func toggleSomeday(_ item: PersonalTodoItem, someday: Bool) async {
        Haptics.tap()
        do {
            _ = try await session.setPersonalTodoSomeday(item.id, someday: someday)
            session.showToast(Toast(
                someday
                    ? String(localized: "Moved to Someday [Tasks Kernel]")
                    : String(localized: "Moved back to Active [Tasks Kernel]"),
                style: .info
            ))
        } catch {
            session.showToast(Toast(TasksKernelFormat.errorMessage(error), style: .error))
        }
    }

    private func delegateItem(_ item: PersonalTodoItem) async {
        Haptics.tap()
        do {
            let address = try await session.delegatePersonalTodo(item.id)
            session.showToast(Toast(String(localized: "Delegated to assistant [Tasks Kernel]"), style: .success))
            showCoreTask(address)
        } catch {
            session.showToast(Toast(TasksKernelFormat.errorMessage(error), style: .error))
        }
    }

    private func deleteItem(_ item: PersonalTodoItem) async {
        do {
            try await session.deletePersonalTodo(item.id)
            Haptics.tap()
            session.showToast(Toast(String(localized: "Personal to-do deleted [Tasks Kernel]"), style: .info))
        } catch {
            session.showToast(Toast(TasksKernelFormat.errorMessage(error), style: .error))
        }
    }
}

/// Narrow filter strip reading only `PersonalTodosStore.list` counts (P5).
private struct PersonalTodosFilterStrip: View {
    let store: PersonalTodosStore
    @Binding var filter: PersonalTodoFilter

    private var items: [CapsuleFilterItemData] {
        let counts = store.list.value.map { TasksKernelFormat.personalCounts($0) }
        return PersonalTodoFilter.allCases.map { bucket in
            let count: Int? = counts.map { c in
                switch bucket {
                case .active: c.active
                case .someday: c.someday
                case .done: c.done
                }
            }
            return CapsuleFilterItemData(
                id: bucket.rawValue,
                title: bucket.title,
                count: count,
                tone: nil,
                symbol: nil,
                countLook: nil
            )
        }
    }

    var body: some View {
        CapsuleFilterBar(
            items: items,
            selection: filter.rawValue,
            choose: { chosen in
                guard let next = PersonalTodoFilter(rawValue: chosen) else { return }
                Haptics.tap()
                filter = next
            },
            scrollID: "tasksKernel.personal.filters",
            itemIDPrefix: "tasksKernel.personal.filter.",
            revealsSelection: true,
            showsTrailing: false
        ) {
            EmptyView()
        }
    }
}

/// Cheap, `Equatable` row for Personal To-dos (P4, P6).
private struct PersonalTodoRow: View, Equatable {
    let item: PersonalTodoItem
    /// In the module's overdue bucket: the due date in the overdue red.
    let overdue: Bool
    let onToggleDone: () -> Void
    let onOpen: () -> Void

    static func == (lhs: PersonalTodoRow, rhs: PersonalTodoRow) -> Bool {
        lhs.item.id == rhs.item.id
            && lhs.overdue == rhs.overdue
            && lhs.item.title == rhs.item.title
            && lhs.item.updatedAt == rhs.item.updatedAt
            && lhs.item.doneAt == rhs.item.doneAt
            && lhs.item.dueAt == rhs.item.dueAt
            && lhs.item.dueDate == rhs.item.dueDate
            && lhs.item.remindAt == rhs.item.remindAt
            && lhs.item.priority == rhs.item.priority
            && lhs.item.section == rhs.item.section
            && lhs.item.somedayUntil == rhs.item.somedayUntil
            && lhs.item.checklist?.count == rhs.item.checklist?.count
            && lhs.item.linkedTasks?.count == rhs.item.linkedTasks?.count
    }

    var body: some View {
        let isDone = item.doneAt != nil
        let dueText = TasksKernelFormat.personalDueBadge(item)
        let doneSteps = item.checklist?.filter(\.done).count ?? 0
        let totalSteps = item.checklist?.count ?? 0
        let linkedCount = item.linkedTasks?.count ?? 0

        HStack(alignment: .top, spacing: Theme.Space.m) {
            Button(action: onToggleDone) {
                ThemedIcon(isDone ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                    .font(Theme.Font.heading)
                    .foregroundStyle(isDone ? Theme.positive : .secondary)
                    .scaledFrame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget)
            }
            .buttonStyle(.plain)
            .disabled(item.scheduleOnly == true)
            .accessibilityLabel(
                isDone
                    ? String(localized: "Reopen personal to-do [Tasks Kernel]")
                    : String(localized: "Complete personal to-do [Tasks Kernel]")
            )
            .accessibilityIdentifier("tasksKernel.personal.row.toggle.\(item.id.rawValue)")

            Button(action: onOpen) {
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        HStack(spacing: Theme.Space.xs) {
                            if item.priority == "high" {
                                ThemedIcon(Theme.Icon.highPriority)
                                    .font(Theme.Font.labelStrong)
                                    .foregroundStyle(Theme.caution)
                                    .accessibilityLabel(String(localized: "High priority [Tasks Kernel]"))
                            }
                            Text(item.title)
                                .font(Theme.Font.body)
                                .strikethrough(isDone)
                                .foregroundStyle(isDone ? .secondary : .primary)
                                .lineLimit(2)
                        }

                        if dueText != nil || item.remindAt != nil || !(item.section ?? "").isEmpty || totalSteps > 0 || linkedCount > 0 {
                            HStack(spacing: Theme.Space.sm) {
                                if let dueText {
                                    Chip(text: dueText, symbol: Theme.Icon.dueDate, look: overdue ? .tint(Theme.danger) : .neutral, compact: true)
                                }
                                if item.remindAt != nil {
                                    ThemedIcon(Theme.Icon.reminder)
                                        .font(Theme.Font.label)
                                        .foregroundStyle(.secondary)
                                        .accessibilityLabel(String(localized: "Reminder set [Tasks Kernel]"))
                                }
                                if let section = item.section, !section.isEmpty {
                                    Chip(text: section, look: .outline, compact: true)
                                }
                                if totalSteps > 0 {
                                    Chip(text: "\(doneSteps)/\(totalSteps)", symbol: Theme.Icon.todo, look: .neutral, compact: true)
                                }
                                if linkedCount > 0 {
                                    Chip(
                                        text: String(localized: "\(linkedCount) linked [Tasks Kernel]"),
                                        symbol: Theme.Icon.link,
                                        look: .tint(Theme.accent),
                                        compact: true
                                    )
                                }
                            }
                        }
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)

                    ThemedIcon(Theme.Icon.disclosure)
                        .font(Theme.Font.label)
                        .foregroundStyle(.tertiary)
                        .padding(.top, Theme.Space.xs)
                        .accessibilityHidden(true)
                }
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
        }
        .padding(.vertical, Theme.Space.xxs)
    }
}

/// Cold-read detail view for a Personal To-do item (`PersonalTodosStore.send(.openDetail)`).
/// Supports inline checklist toggles, editing, Someday/Restore, one-tap delegation to Core `TaskAddress`,
/// opening linked Core Tasks, and sending to main chat.
struct PersonalTodoDetailView: View {
    let itemID: PersonalTodoID
    let store: PersonalTodosStore
    let session: TasksKernelSession

    @Environment(\.dismiss) private var dismiss
    @State private var showEdit = false
    @State private var showDeleteConfirm = false
    @State private var showHandoffSheet = false
    @State private var delegating = false
    @State private var actionError: String? = nil
    @State private var openedCoreTask: CoreTaskDetailRoute? = nil

    private var detailState: TaskLoadState<PersonalTodoItem> {
        guard store.selectedItem == itemID else { return .loading(previous: nil) }
        return store.detail
    }

    var body: some View {
        content
            .themedGroupedPage()
            .detailTitle(detailState.value?.title ?? String(localized: "Personal To-Do [Tasks Kernel]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { toolbarContent }
            .task(id: itemID) {
                await store.send(.openDetail(itemID))
            }
            .navigationDestination(item: $openedCoreTask) { route in
                CoreTaskDetailView(address: route.address, session: session)
            }
            .sheet(isPresented: $showEdit) {
                if let item = detailState.value {
                    PersonalTodoEditorSheet(mode: .edit(item), session: session)
                }
            }
            .sheet(isPresented: $showHandoffSheet) {
                if let item = detailState.value {
                    PersonalTodoHandoffSheet(item: item, session: session)
                }
            }
            .accessibleConfirmationDialog(
                String(localized: "Delete Personal To-Do [Tasks Kernel]"),
                isPresented: $showDeleteConfirm,
                titleVisibility: .visible,
                hasCancel: true
            ) {
                Button(String(localized: "Delete [Tasks Kernel]"), role: .destructive) {
                    Task { await deleteItem() }
                }
                .accessibilityIdentifier("tasksKernel.personal.detail.delete.confirm")
                Button(String(localized: "Cancel [Tasks Kernel]"), role: .cancel) {}
            } message: {
                Text("Delete this personal to-do? Any delegated tasks remain intact. [Tasks Kernel]")
            }
            .accessibilityIdentifier("tasksKernel.personal.detail")
    }

    @ToolbarContentBuilder
    private var toolbarContent: some ToolbarContent {
        if let item = detailState.value {
            ToolbarItem(placement: .primaryAction) {
                if session.personalWriteBusy || delegating {
                    RowProgress()
                } else {
                    Menu {
                        if item.scheduleOnly != true {
                            Button {
                                showEdit = true
                            } label: {
                                Label(String(localized: "Edit [Tasks Kernel]"), systemImage: Theme.Icon.edit)
                            }
                            .accessibilityIdentifier("tasksKernel.personal.detail.menu.edit")
                        }

                        if item.doneAt == nil {
                            let isSomeday = TasksKernelFormat.isPersonalSomeday(item)
                            Button {
                                Task { await toggleSomeday(someday: !isSomeday) }
                            } label: {
                                Label(
                                    isSomeday
                                        ? String(localized: "Move to Active [Tasks Kernel]")
                                        : String(localized: "Move to Someday [Tasks Kernel]"),
                                    systemImage: isSomeday ? Theme.Icon.restoreShelved : Theme.Icon.someday
                                )
                            }
                        }

                        if item.doneAt != nil || TasksKernelFormat.isPersonalSomeday(item) {
                            Button {
                                Task { await restoreItem() }
                            } label: {
                                Label(String(localized: "Restore [Tasks Kernel]"), systemImage: Theme.Icon.restoreShelved)
                            }
                        }

                        if item.scheduleOnly != true {
                            Button {
                                showHandoffSheet = true
                            } label: {
                                Label(String(localized: "Send to Main Chat [Tasks Kernel]"), systemImage: Theme.Icon.handoff)
                            }

                            Divider()

                            Button(role: .destructive) {
                                showDeleteConfirm = true
                            } label: {
                                Label(String(localized: "Delete [Tasks Kernel]"), systemImage: Theme.Icon.delete)
                            }
                        }
                    } label: {
                        ThemedIcon(Theme.Icon.moreMenu)
                    }
                    .accessibilityLabel(String(localized: "To-Do Actions [Tasks Kernel]"))
                    .accessibilityIdentifier("tasksKernel.personal.detail.menu")
                }
            }
        }
    }

    @ViewBuilder
    private var content: some View {
        switch detailState {
        case .idle, .loading(nil):
            VStack(spacing: Theme.Space.m) {
                RowProgress()
                Text("Loading personal to-do… [Tasks Kernel]")
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        case .loading(let previous?):
            detailList(previous, loadError: nil)
        case .loaded(let item):
            detailList(item, loadError: nil)
        case .failed(let error, let previous):
            if let previous {
                detailList(previous, loadError: error)
            } else {
                EmptyStateView(
                    symbol: Theme.Icon.error,
                    title: String(localized: "Couldn't Load Item [Tasks Kernel]"),
                    message: TasksKernelFormat.errorMessage(error),
                    action: (title: String(localized: "Retry [Tasks Kernel]"), run: {
                        Task { await store.send(.openDetail(itemID)) }
                    }),
                    tint: Theme.caution
                )
                .padding(Theme.Space.xl)
            }
        }
    }

    private func detailList(_ item: PersonalTodoItem, loadError: (any Error)?) -> some View {
        let isDone = item.doneAt != nil
        let isSomeday = TasksKernelFormat.isPersonalSomeday(item)
        return List {
            if let actionError {
                Section {
                    NoticeBanner(text: actionError, tone: .danger, symbol: Theme.Icon.error, dismiss: {
                        self.actionError = nil
                    })
                    .listRowInsets(EdgeInsets())
                    .listRowBackground(Color.clear)
                }
            }

            if let loadError {
                Section {
                    NoticeBanner(text: TasksKernelFormat.errorMessage(loadError), tone: .caution, symbol: Theme.Icon.error) {
                        Button(String(localized: "Retry [Tasks Kernel]")) {
                            Task { await store.send(.openDetail(itemID)) }
                        }
                    }
                    .listRowInsets(EdgeInsets())
                    .listRowBackground(Color.clear)
                }
            }

            Section {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Text(item.title)
                        .font(Theme.Font.title)
                        .strikethrough(isDone)
                        .foregroundStyle(isDone ? .secondary : .primary)

                    HStack(spacing: Theme.Space.sm) {
                        if isDone {
                            Chip(text: String(localized: "Done [Tasks Kernel]"), symbol: Theme.Icon.successFilled, look: .tint(Theme.positive))
                        } else if isSomeday {
                            Chip(text: String(localized: "Someday [Tasks Kernel]"), symbol: Theme.Icon.someday, look: .tint(Theme.somedayTint))
                        } else {
                            Chip(text: String(localized: "Active [Tasks Kernel]"), look: .neutral)
                        }
                        if item.priority == "high" {
                            Chip(text: String(localized: "High Priority [Tasks Kernel]"), symbol: Theme.Icon.highPriority, look: .tint(Theme.caution))
                        }
                        if let section = item.section, !section.isEmpty {
                            Chip(text: section, look: .outline)
                        }
                    }

                    HStack(spacing: Theme.Space.s) {
                        if item.scheduleOnly != true {
                            Button {
                                Task { await toggleDone(item) }
                            } label: {
                                Label(
                                    isDone ? String(localized: "Reopen [Tasks Kernel]") : String(localized: "Done [Tasks Kernel]"),
                                    systemImage: isDone ? Theme.Icon.restoreShelved : Theme.Icon.done
                                )
                                .lineLimit(1)
                            }
                            .themedButton(prominent: !isDone)
                            .disabled(session.personalWriteBusy || delegating)
                            .accessibilityIdentifier("tasksKernel.personal.detail.toggleDone")
                        }

                        if session.coreAccess.canRead {
                            Button {
                                Task { await delegateToCore(item) }
                            } label: {
                                Label(String(localized: "Delegate [Tasks Kernel]"), systemImage: Theme.Icon.routeToTask)
                                    .lineLimit(1)
                            }
                            .themedButton()
                            .disabled(session.personalWriteBusy || delegating)
                            .accessibilityIdentifier("tasksKernel.personal.detail.delegate")
                        }
                    }
                    .padding(.top, Theme.Space.xs)
                }
                .padding(.vertical, Theme.Space.xs)
                .themedRow()
            }

            if let notes = item.notes, !notes.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                Section(String(localized: "Notes [Tasks Kernel]")) {
                    Text(notes)
                        .font(Theme.Font.body)
                        .textSelection(.enabled)
                        .themedRow()
                }
            }

            if let checklist = item.checklist, !checklist.isEmpty {
                Section(String(localized: "Checklist [Tasks Kernel]")) {
                    ForEach(checklist) { step in
                        let row = HStack(spacing: Theme.Space.s) {
                            ThemedIcon(step.done ? Theme.Icon.checkedBox : Theme.Icon.uncheckedBox)
                                .foregroundStyle(step.done ? Theme.positive : .secondary)
                            Text(step.title)
                                .font(Theme.Font.body)
                                .strikethrough(step.done)
                                .foregroundStyle(step.done ? .secondary : .primary)
                            Spacer()
                        }
                        .contentShape(.rect)
                        if item.scheduleOnly == true {
                            row.themedRow()
                        } else {
                            Button {
                                Task { await toggleStep(step, in: item) }
                            } label: {
                                row
                            }
                            .buttonStyle(.plain)
                            .themedRow()
                        }
                    }
                }
            }

            if let linked = item.linkedTasks, !linked.isEmpty {
                Section(String(localized: "Delegated Core Tasks [Tasks Kernel]")) {
                    ForEach(linked, id: \.id) { task in
                        Button {
                            Haptics.tap()
                            openedCoreTask = CoreTaskDetailRoute(address: task.address(in: store.manager))
                        } label: {
                            HStack(spacing: Theme.Space.s) {
                                ThemedIcon(TasksKernelFormat.phaseSymbol(task.phase))
                                    .foregroundStyle(TasksKernelFormat.phaseTone(task.phase).dot)
                                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                    Text(task.title.rawValue)
                                        .font(Theme.Font.body)
                                        .foregroundStyle(.primary)
                                    Text(TasksKernelFormat.phaseTitle(task.phase))
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(.secondary)
                                }
                                Spacer()
                                ThemedIcon(Theme.Icon.disclosure)
                                    .font(Theme.Font.label)
                                    .foregroundStyle(.tertiary)
                            }
                            .contentShape(.rect)
                        }
                        .buttonStyle(.plain)
                        .themedRow()
                        .accessibilityIdentifier("tasksKernel.personal.detail.linked.\(task.id.rawValue)")
                    }
                }
            }

            if let handoffs = item.handoffs, !handoffs.isEmpty {
                Section(String(localized: "Handoffs [Tasks Kernel]")) {
                    ForEach(Array(handoffs.enumerated()), id: \.offset) { _, handoff in
                        HStack(spacing: Theme.Space.s) {
                            ThemedIcon(Theme.Icon.handoff)
                                .foregroundStyle(.secondary)
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text(handoff.title ?? handoff.session.sessionID.rawValue)
                                    .font(Theme.Font.secondary)
                                Text(TasksKernelFormat.shortDateTime(handoff.at))
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(.secondary)
                            }
                            Spacer()
                        }
                        .themedRow()
                    }
                }
            }

            Section(String(localized: "Schedule [Tasks Kernel]")) {
                if let due = TasksKernelFormat.personalDueBadge(item) {
                    LabeledContent(String(localized: "Due [Tasks Kernel]"), value: due)
                        .themedRow()
                }
                if let remindAt = item.remindAt {
                    LabeledContent(String(localized: "Reminder [Tasks Kernel]"), value: TasksKernelFormat.shortDateTime(remindAt))
                        .themedRow()
                }
                LabeledContent(String(localized: "Created [Tasks Kernel]"), value: TasksKernelFormat.shortDateTime(item.createdAt))
                    .themedRow()
                if let doneAt = item.doneAt {
                    LabeledContent(String(localized: "Completed [Tasks Kernel]"), value: TasksKernelFormat.shortDateTime(doneAt))
                        .themedRow()
                }
            }
        }
        .themedPage()
        .refreshable { await store.send(.openDetail(itemID)) }
    }

    private func toggleDone(_ item: PersonalTodoItem) async {
        actionError = nil
        do {
            _ = try await session.togglePersonalTodoDone(item)
            Haptics.tap()
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func toggleStep(_ step: PersonalTodoStep, in item: PersonalTodoItem) async {
        guard item.scheduleOnly != true else { return }
        guard let steps = item.checklist else { return }
        actionError = nil
        let updated = steps.map {
            $0.id == step.id ? PersonalTodoStep(id: $0.id, title: $0.title, done: !$0.done) : $0
        }
        do {
            _ = try await session.editPersonalTodo(item.id, PersonalTodoEdit(plan: PersonalTodoPlan(checklist: updated)))
            Haptics.tap()
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func toggleSomeday(someday: Bool) async {
        actionError = nil
        do {
            _ = try await session.setPersonalTodoSomeday(itemID, someday: someday)
            Haptics.tap()
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func restoreItem() async {
        actionError = nil
        do {
            _ = try await session.restorePersonalTodo(itemID)
            Haptics.tap()
            session.showToast(Toast(String(localized: "Personal to-do restored [Tasks Kernel]"), style: .success))
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func delegateToCore(_ item: PersonalTodoItem) async {
        delegating = true
        actionError = nil
        defer { delegating = false }
        do {
            let address = try await session.delegatePersonalTodo(item.id)
            Haptics.tap()
            session.showToast(Toast(String(localized: "Delegated to assistant [Tasks Kernel]"), style: .success))
            openedCoreTask = CoreTaskDetailRoute(address: address)
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }

    private func deleteItem() async {
        actionError = nil
        do {
            try await session.deletePersonalTodo(itemID)
            Haptics.tap()
            session.showToast(Toast(String(localized: "Personal to-do deleted [Tasks Kernel]"), style: .info))
            dismiss()
        } catch {
            actionError = TasksKernelFormat.errorMessage(error)
        }
    }
}

/// Create / Edit sheet for Personal To-dos. Preserves draft on failure (including HTTP 409)
/// and encodes omitted vs cleared dates explicitly via `PersonalTodoDateChange`.
struct PersonalTodoEditorSheet: View {
    enum Mode {
        case create
        case edit(PersonalTodoItem)
    }

    let mode: Mode
    let session: TasksKernelSession

    @Environment(\.dismiss) private var dismiss
    @State private var title: String
    @State private var notes: String
    @State private var section: String
    @State private var priority: PersonalTodoPlan.Priority
    @State private var hasDue: Bool
    @State private var allDayDue: Bool
    @State private var dueDateValue: Date
    @State private var hasReminder: Bool
    @State private var remindAtValue: Date
    @State private var steps: [PersonalTodoStep]
    @State private var newStepTitle = ""
    @State private var saving = false
    @State private var errorMessage: String? = nil

    private let hadInitialDueAt: Bool
    private let hadInitialDueDate: Bool
    private let hadInitialReminder: Bool

    /// `due`: a new one made on the calendar (#24892), due where it was tapped, as the calendar's own New To-Do starts.
    init(mode: Mode, session: TasksKernelSession, due: TodoCalendarSlot? = nil) {
        self.mode = mode
        self.session = session
        switch mode {
        case .create:
            _title = State(initialValue: "")
            _notes = State(initialValue: "")
            _section = State(initialValue: "")
            _priority = State(initialValue: .normal)
            _hasDue = State(initialValue: due != nil)
            _allDayDue = State(initialValue: due?.time == nil)
            _dueDateValue = State(initialValue: due.map { slot in
                slot.time ?? Calendar.current.date(bySettingHour: TodoCalendar.morning + 1, minute: 0, second: 0, of: slot.day) ?? slot.day
            } ?? Date())
            _hasReminder = State(initialValue: false)
            _remindAtValue = State(initialValue: Date().addingTimeInterval(3600))
            _steps = State(initialValue: [])
            hadInitialDueAt = false
            hadInitialDueDate = false
            hadInitialReminder = false
        case .edit(let item):
            _title = State(initialValue: item.title)
            _notes = State(initialValue: item.notes ?? "")
            _section = State(initialValue: item.section ?? "")
            _priority = State(initialValue: PersonalTodoPlan.Priority(rawValue: item.priority ?? "") ?? .normal)
            let initialDueAt = item.dueAt
            let initialCivil = item.dueDate.flatMap { TasksKernelFormat.parseCivilDate($0) }
            _hasDue = State(initialValue: initialDueAt != nil || initialCivil != nil)
            _allDayDue = State(initialValue: initialDueAt == nil)
            _dueDateValue = State(initialValue: initialDueAt ?? initialCivil ?? Date())
            _hasReminder = State(initialValue: item.remindAt != nil)
            _remindAtValue = State(initialValue: item.remindAt ?? Date().addingTimeInterval(3600))
            _steps = State(initialValue: item.checklist ?? [])
            hadInitialDueAt = initialDueAt != nil
            hadInitialDueDate = item.dueDate != nil
            hadInitialReminder = item.remindAt != nil
        }
    }

    private var trimmedTitle: String {
        title.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private var isEditing: Bool {
        if case .edit = mode { return true }
        return false
    }

    var body: some View {
        NavigationStack {
            Form {
                if let errorMessage {
                    Section {
                        NoticeBanner(text: errorMessage, tone: .danger, symbol: Theme.Icon.error)
                            .listRowInsets(EdgeInsets())
                            .listRowBackground(Color.clear)
                            .accessibilityIdentifier("tasksKernel.personal.editor.error")
                    }
                }

                Section(String(localized: "Personal To-Do [Tasks Kernel]")) {
                    TextField(String(localized: "Title [Tasks Kernel]"), text: $title)
                        .font(Theme.Font.body)
                        .accessibilityIdentifier("tasksKernel.personal.editor.title")
                    TextField(String(localized: "Notes (optional) [Tasks Kernel]"), text: $notes, axis: .vertical)
                        .font(Theme.Font.body)
                        .lineLimit(2...6)
                        .accessibilityIdentifier("tasksKernel.personal.editor.notes")
                    TextField(String(localized: "Section (optional) [Tasks Kernel]"), text: $section)
                        .font(Theme.Font.body)
                        .accessibilityIdentifier("tasksKernel.personal.editor.section")
                }

                Section(String(localized: "Schedule & Priority [Tasks Kernel]")) {
                    Picker(String(localized: "Priority [Tasks Kernel]"), selection: $priority) {
                        Text("Normal [Tasks Kernel]").tag(PersonalTodoPlan.Priority.normal)
                        Text("High [Tasks Kernel]").tag(PersonalTodoPlan.Priority.high)
                        Text("Low [Tasks Kernel]").tag(PersonalTodoPlan.Priority.low)
                    }
                    .accessibilityIdentifier("tasksKernel.personal.editor.priority")

                    Toggle(String(localized: "Due Date [Tasks Kernel]"), isOn: $hasDue)
                        .accessibilityIdentifier("tasksKernel.personal.editor.hasDue")
                    if hasDue {
                        Toggle(String(localized: "All Day [Tasks Kernel]"), isOn: $allDayDue)
                        FormDatePicker(
                            LocalizedStringKey("Due [Tasks Kernel]"),
                            selection: $dueDateValue,
                            displayedComponents: allDayDue ? [.date] : [.date, .hourAndMinute],
                            identifier: "tasksKernel.personal.editor.duePicker"
                        )
                    }

                    Toggle(String(localized: "Reminder [Tasks Kernel]"), isOn: $hasReminder)
                        .accessibilityIdentifier("tasksKernel.personal.editor.hasReminder")
                    if hasReminder {
                        FormDatePicker(
                            LocalizedStringKey("Remind At [Tasks Kernel]"),
                            selection: $remindAtValue,
                            displayedComponents: [.date, .hourAndMinute],
                            identifier: "tasksKernel.personal.editor.remindPicker"
                        )
                    }
                }

                Section(String(localized: "Checklist [Tasks Kernel]")) {
                    ForEach(steps) { step in
                        HStack(spacing: Theme.Space.s) {
                            ThemedIcon(step.done ? Theme.Icon.checkedBox : Theme.Icon.uncheckedBox)
                                .foregroundStyle(step.done ? Theme.positive : .secondary)
                            Text(step.title)
                                .font(Theme.Font.body)
                            Spacer()
                            Button {
                                steps.removeAll { $0.id == step.id }
                            } label: {
                                ThemedIcon(Theme.Icon.close)
                                    .foregroundStyle(.secondary)
                            }
                            .buttonStyle(.plain)
                            .accessibilityLabel(String(localized: "Remove step [Tasks Kernel]"))
                        }
                    }

                    HStack(spacing: Theme.Space.s) {
                        TextField(String(localized: "Add step [Tasks Kernel]"), text: $newStepTitle)
                            .font(Theme.Font.body)
                            .onSubmit { appendStep() }
                        Button(String(localized: "Add [Tasks Kernel]")) { appendStep() }
                            .disabled(newStepTitle.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                    }
                }
            }
            .themedPage()
            .navigationTitle(isEditing ? String(localized: "Edit Personal To-Do [Tasks Kernel]") : String(localized: "New Personal To-Do [Tasks Kernel]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(disabled: saving) { dismiss() }
                ToolbarItem(placement: .confirmationAction) {
                    if saving {
                        RowProgress()
                    } else {
                        Button(isEditing ? String(localized: "Save [Tasks Kernel]") : String(localized: "Add [Tasks Kernel]")) {
                            Task { await submit() }
                        }
                        .disabled(trimmedTitle.isEmpty)
                        .accessibilityIdentifier("tasksKernel.personal.editor.submit")
                    }
                }
            }
        }
    }

    private func appendStep() {
        let trimmed = newStepTitle.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        steps.append(PersonalTodoStep(id: UUID().uuidString, title: trimmed, done: false))
        newStepTitle = ""
    }

    private func buildPlan() -> PersonalTodoPlan {
        let dueAtChange: PersonalTodoDateChange
        let dueDateChange: PersonalTodoDateChange
        if hasDue {
            if allDayDue {
                dueDateChange = .set(TasksKernelFormat.civilDateString(from: dueDateValue))
                dueAtChange = hadInitialDueAt ? .clear : .unchanged
            } else {
                dueAtChange = .set(TasksKernelFormat.rfc3339String(from: dueDateValue))
                dueDateChange = hadInitialDueDate ? .clear : .unchanged
            }
        } else {
            dueAtChange = hadInitialDueAt ? .clear : .unchanged
            dueDateChange = hadInitialDueDate ? .clear : .unchanged
        }

        let remindChange: PersonalTodoDateChange
        if hasReminder {
            remindChange = .set(TasksKernelFormat.rfc3339String(from: remindAtValue))
        } else {
            remindChange = hadInitialReminder ? .clear : .unchanged
        }

        let trimmedSection = section.trimmingCharacters(in: .whitespacesAndNewlines)
        return PersonalTodoPlan(
            dueAt: dueAtChange,
            dueDate: dueDateChange,
            remindAt: remindChange,
            priority: priority,
            section: isEditing ? trimmedSection : (trimmedSection.isEmpty ? nil : trimmedSection),
            checklist: steps.isEmpty && !isEditing ? nil : steps
        )
    }

    private func submit() async {
        guard !trimmedTitle.isEmpty, !saving else { return }
        saving = true
        errorMessage = nil
        let trimmedNotes = notes.trimmingCharacters(in: .whitespacesAndNewlines)
        let plan = buildPlan()
        do {
            switch mode {
            case .create:
                _ = try await session.createPersonalTodo(
                    PersonalTodoCreate(
                        title: trimmedTitle,
                        notes: trimmedNotes.isEmpty ? nil : trimmedNotes,
                        plan: plan
                    )
                )
                Haptics.tap()
                session.showToast(Toast(String(localized: "Personal to-do added [Tasks Kernel]"), style: .success))
            case .edit(let item):
                _ = try await session.editPersonalTodo(
                    item.id,
                    PersonalTodoEdit(
                        title: trimmedTitle,
                        notes: notes,
                        plan: plan
                    )
                )
                Haptics.tap()
                session.showToast(Toast(String(localized: "Personal to-do saved [Tasks Kernel]"), style: .success))
            }
            dismiss()
        } catch {
            saving = false
            errorMessage = TasksKernelFormat.errorMessage(error)
        }
    }
}

/// Sends a Personal To-do directly to the Assistant's main chat (`PersonalTodosClient.sendToMain`).
private struct PersonalTodoHandoffSheet: View {
    let item: PersonalTodoItem
    let session: TasksKernelSession

    @Environment(\.dismiss) private var dismiss
    @State private var message: String
    @State private var clientID = ""
    @State private var sending = false
    @State private var errorMessage: String? = nil

    init(item: PersonalTodoItem, session: TasksKernelSession) {
        self.item = item
        self.session = session
        _message = State(initialValue: item.title)
    }

    private var trimmedMessage: String {
        message.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    var body: some View {
        NavigationStack {
            Form {
                if let errorMessage {
                    Section {
                        NoticeBanner(text: errorMessage, tone: .danger, symbol: Theme.Icon.error)
                            .listRowInsets(EdgeInsets())
                            .listRowBackground(Color.clear)
                    }
                }
                Section(String(localized: "Message to Assistant [Tasks Kernel]")) {
                    TextField(String(localized: "What should the assistant help with? [Tasks Kernel]"), text: $message, axis: .vertical)
                        .font(Theme.Font.body)
                        .lineLimit(3...8)
                }
            }
            .themedPage()
            .navigationTitle(String(localized: "Send to Main Chat [Tasks Kernel]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(disabled: sending) { dismiss() }
                ToolbarItem(placement: .confirmationAction) {
                    if sending {
                        RowProgress()
                    } else {
                        Button(String(localized: "Send [Tasks Kernel]")) {
                            Task { await send() }
                        }
                        .disabled(trimmedMessage.isEmpty)
                    }
                }
            }
        }
    }

    private func send() async {
        guard !trimmedMessage.isEmpty, !sending else { return }
        if clientID.isEmpty { clientID = UUID().uuidString }
        sending = true
        errorMessage = nil
        do {
            _ = try await session.sendPersonalTodoToMain(item.id, text: trimmedMessage, clientID: clientID)
            Haptics.tap()
            session.showToast(Toast(String(localized: "Sent to main chat [Tasks Kernel]"), style: .success))
            dismiss()
        } catch {
            sending = false
            errorMessage = TasksKernelFormat.errorMessage(error)
        }
    }
}
#endif
