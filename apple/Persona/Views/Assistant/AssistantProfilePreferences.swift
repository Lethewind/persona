#if os(iOS)
import SwiftUI

/// The assistant's chat preferences, opened as a leaf page from the profile.
struct AssistantProfilePreferences: View {
    @Environment(AppModel.self) private var model
    @State private var nextSuggestionsModel = NextSuggestionsModel()
    @State private var savingRelayReplies = false
    @State private var savingFollowUpBehavior = false
    @StoredValue(AssistantReplyPresentation.preferenceKey) private var minimalReplies = AssistantReplyPresentation.enabledByDefault

    var body: some View {
        SettingsForm {
            if UIDevice.current.userInterfaceIdiom == .phone {
                Section {
                    Toggle(isOn: $minimalReplies) {
                        Label("Minimal Replies", systemImage: Theme.Icon.replyMotion)
                    }
                    .accessibilityIdentifier("assistant-minimal-replies")
                } footer: {
                    Text("Show replies when they’re ready, with steps in one line. Turn off to see replies as they’re written.")
                }
                Section {
                    NavigationLink(value: AssistantProfileRoute.replySpeech) {
                        Label("Read Replies Aloud", systemImage: Theme.Icon.answersAloud)
                    }
                    .accessibilityIdentifier("reply-speech-settings")
                }
            }
            if let quiet = quietTasks {
                Section {
                    Toggle(isOn: quiet) {
                        Label(Self.quietTitle, systemImage: Theme.Icon.notifications).lineLimit(1)
                    }
                    .accessibilityIdentifier("assistant-main-tasks-quiet")
                } header: {
                    Text("Task Notifications")
                } footer: {
                    Text(Self.quietFooter)
                }
            }
            if let folded = backgroundFolded {
                Section {
                    Toggle(isOn: folded) {
                        Label(Self.foldTitle, systemImage: Theme.Icon.collapseAll)
                    }
                    .accessibilityIdentifier("assistant-main-background-folded")
                } footer: {
                    Text(Self.foldFooter)
                }
            }
            if let followUp = followUpBehavior {
                Section {
                    Picker(selection: followUp) {
                        Text(Self.followUpQueueLabel).lineLimit(1).tag(false)
                        Text(Self.followUpImmediateLabel).lineLimit(1).tag(true)
                    } label: {
                        Label(Self.followUpTitle, systemImage: Theme.Icon.reported).lineLimit(1)
                    }
                    .pickerStyle(.menu)
                    .disabled(savingFollowUpBehavior)
                    .accessibilityIdentifier("assistant-follow-up-behavior")
                } footer: {
                    Text(Self.followUpFooter)
                }
            }
            if let relay = routineRelayReplies {
                Section {
                    Toggle(isOn: relay) { Label(Self.relayTitle, systemImage: Theme.Icon.collapseAll) }
                        .disabled(savingRelayReplies || !model.mainBackgroundFolded)
                        .accessibilityIdentifier("assistant-fold-routine-relays")
                } footer: {
                    Text(model.mainBackgroundFolded ? Self.relayFooter : Self.relayPrerequisite)
                }
            }
            if let recent = recentTaskChats {
                Section {
                    Toggle(isOn: recent) {
                        Label(AssistantProfileView.recentTitle, systemImage: Theme.Icon.schedule).lineLimit(1)
                    }
                    .accessibilityIdentifier("assistant-recent-task-chats")
                } header: {
                    Text(AssistantProfileView.recentHeading)
                } footer: {
                    Text(Self.recentFooter)
                }
            }
            if let suggestions = nextSuggestions {
                Section {
                    Toggle(isOn: suggestions) {
                        Label(Self.nextSuggestionsTitle, systemImage: Theme.Icon.ai).lineLimit(1)
                    }
                    .accessibilityIdentifier("assistant-next-suggestions")
                    .disabled(nextSuggestionsModel.saving)
                } footer: {
                    Text(Self.nextSuggestionsFooter)
                }
            }
            if let dashboards {
                Section {
                    // Wraps rather than truncates: the Japanese and English names are long, and this is a label, not a button.
                    Toggle(isOn: dashboards) {
                        Label(DashboardsUI.switchTitle, systemImage: Theme.Icon.pluginChart)
                    }
                    .accessibilityIdentifier("assistant-dashboards")
                } footer: {
                    Text(DashboardsUI.switchFooter)
                }
            }
        }
        .stackSegment()
        .themedGroupedPage()
        .pageTitle(String(localized: "Chat Settings"))
        .task(id: AssistantProfileScope(model)) {
            async let suggestions: Void = nextSuggestionsModel.restart()
            await model.refreshAssistant()
            await suggestions
        }
        #if DEBUG || PERF_SIGNPOST
        .screenProbe("assistant-next-suggestions", NextSuggestionsProbe(loaded: nextSuggestionsModel.loaded))
        #endif
    }

    private struct NextSuggestionsProbe: Encodable, Equatable {
        let loaded: Bool
    }

    /// Tasks sent from the main chat notify only in the main chat (#1731); nil (no switch) from a hub without the setting.
    private var quietTasks: Binding<Bool>? {
        guard let on = model.assistantConfig?.mainTasksQuiet else { return nil }
        return Binding(get: { on }, set: { v in Task { await model.setMainTasksQuiet(v) } })
    }
    private static let quietTitle = String(localized: "Notify Only in Main Chat")
    private static let quietFooter = String(localized: "Tasks started from the main chat stay out of the Dynamic Island, notifications, and badges. Persona tells you in the main chat when they finish, need your answer, or fail. Only affects tasks started from now on.")

    /// The main conversation and the leader conversations fold their background rounds (docs/apple/ios.md
    /// "Background rounds", #6595); nil (no switch) from a hub without the setting.
    private var backgroundFolded: Binding<Bool>? {
        guard model.assistantConfig?.mainBackgroundFolded != nil else { return nil }
        return Binding(get: { model.mainBackgroundFolded }, set: { v in Task { await model.setMainBackgroundFolded(v) } })
    }
    /// Follow-ups in Assistant and Agents. Hidden when the hub omits the preference.
    private var followUpBehavior: Binding<Bool>? {
        guard let on = model.assistantConfig?.interjectBackground else { return nil }
        return Binding(get: { model.assistantConfig?.interjectBackground ?? on }, set: { value in
            guard !savingFollowUpBehavior, value != (model.assistantConfig?.interjectBackground ?? on) else { return }
            savingFollowUpBehavior = true
            Task {
                await model.setInterjectBackground(value)
                savingFollowUpBehavior = false
            }
        })
    }
    private static let followUpTitle = String(localized: "While Replying")
    private static let followUpQueueLabel = String(localized: "Queue (Default)")
    private static let followUpImmediateLabel = String(localized: "Steer")
    private static let followUpFooter = String(localized: "Applies to Assistant and coding Agents. Queue waits for the current reply to finish. Steer guides the reply right away when supported, or stops it and sends your message. Messages wait while a question or approval is pending.")
    private var routineRelayReplies: Binding<Bool>? {
        guard let current = model.assistantConfig?.foldRoutineRelayReplies else { return nil }
        return Binding(get: { model.assistantConfig?.foldRoutineRelayReplies ?? current }, set: { value in
            guard model.mainBackgroundFolded, !savingRelayReplies else { return }
            savingRelayReplies = true
            Task { await model.setRoutineRelayReplies(value); savingRelayReplies = false }
        })
    }
    private static let relayTitle = String(localized: "Fold Routine Replies from Other Chats")
    private static let relayFooter = String(localized: "Fold routine replies from other chats into one line in the main chat and skip their completion notifications. Questions and replies marked for you stay visible. Turn this off to use your usual display and notification settings.")
    private static let relayPrerequisite = String(localized: "Turn on Fold Background Updates to fold routine replies and skip their completion notifications.")
    private static let foldTitle = String(localized: "Fold Background Updates")
    private static let foldFooter = String(localized: "In the main chat and chats that follow tasks, fold updates from other chats, scheduled tasks, and follow-ups into one expandable line. Updates that need your attention stay open. Turn this off to show background updates in full.")

    /// The sidebar's Recent lists the scheduled tasks' chats too (#8324), one value for all of the user's devices; nil
    /// (no switch) from a hub without the setting. All Chats' menu has the same switch (`AutoConversationsView`).
    private var recentTaskChats: Binding<Bool>? {
        guard let on = model.assistantConfig?.recentTaskChats else { return nil }
        return Binding(get: { on }, set: { v in Task { await model.setRecentTaskChats(v) } })
    }
    private static let recentFooter = String(localized: "Chats your scheduled tasks and the background supervisor start also appear in the sidebar's Recent, by time. All your devices follow.")

    /// Hub-made next-message suggestions (#4696); nil (no switch) from a hub without the setting.
    private var nextSuggestions: Binding<Bool>? {
        guard let on = nextSuggestionsModel.value else { return nil }
        return Binding(get: { nextSuggestionsModel.value ?? on }, set: { v in Task { await nextSuggestionsModel.set(v) } })
    }
    /// Let Persona make dashboards (#15017); nil (no switch) without the hub's `assistant_pages`, with another assistant
    /// shown (only the default one has Dashboards), or before the settings are read. An absent value is off.
    private var dashboards: Binding<Bool>? {
        guard model.dashboardsOffered, let config = model.assistantConfig else { return nil }
        let on = config.dashboards ?? false
        return Binding(get: { on }, set: { v in Task { await model.setDashboards(v) } })
    }
    private static let nextSuggestionsTitle = String(localized: "Suggest the Next Message")
    private static let nextSuggestionsFooter = String(localized: "After a reply in a chat you have open, a small model suggests what you might send next, above the empty message box. Claude Code in a terminal keeps its own suggestions. Uses one extra model call per reply; the model is set under Model configuration › Next-message suggestions.")

}
#endif
