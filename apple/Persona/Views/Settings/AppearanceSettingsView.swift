import BeautifulUI
import SwiftUI

// Settings › Appearance (2026-11-01): laid out like Connectors, one row per thing that changes how the app looks
// (Avatar, Theme Color, Interface Style, Light & Dark on iPhone and iPad), each opening its own page; the first three are apart (docs/apple/ios.md「Design language」).
// Glow While Replying is a switch in place, not a page: it is one on/off choice (iOS only, `ComposerGlow`); so are
// Reply Animation after it (`ReplyMotion`, #26224), Return Key Sends (`ReturnSends`, #8178), and Hold to Transcribe
// Input Box (`ComposerFieldHold`, #32910).
// The home screen icon is the Avatar's, not a row of its own (#3203). Picking anything
// there rebuilds the whole tree (`AppModel.look`); the settings path lives in AppModel, so the
// rebuilt app is back on the same page.

/// Settings › Appearance: unified appearance choices (theme color, interface style, light/dark, and Agent icon style).
struct AppearanceSection: View {
    @Environment(AppModel.self) private var model
    #if os(iOS)
    private let layoutDisplay = AgentListDisplayChoice()
    @StoredValue(NavigationLayout.key) private var navigation = ""
    #endif
    @StoredValue(ComposerGlowPrefs.enabledKey) private var composerGlow = false
    @StoredValue(ReplyMotion.enabledKey) private var replyMotion = true
    @StoredValue(AgentIconPrefs.backdropKey) private var agentBackdropRaw = AgentIconPrefs.Backdrop.none.rawValue
    @StoredValue(AgentIconPrefs.showEngineBadgeKey) private var agentEngineBadge = true
    #if os(iOS)
    @StoredValue(ReturnSends.enabledKey) private var returnSends = false
    @StoredValue(ComposerFieldHold.enabledKey) private var holdFieldToTranscribe = ComposerFieldHold.enabledByDefault
    #endif
    @StoredValue(ScreenshotBannerPrefs.enabledKey) private var screenshotBanner = ScreenshotBannerPrefs.enabledByDefault

    private var agentBackdropBinding: Binding<AgentIconPrefs.Backdrop> {
        Binding(
            get: { AgentIconPrefs.Backdrop(rawValue: agentBackdropRaw) ?? .none },
            set: { agentBackdropRaw = $0.rawValue }
        )
    }

    var body: some View {
        Section {
            Group {
                NavigationLink(value: SettingsPage.themeColor) {
                    SettingsRow(title: String(localized: "Theme Color"), symbol: Theme.Icon.themeColor, tint: Theme.accent, value: model.themeColor.title, look: .oneLine)
                }
                .settingsListRow(SettingsPage.themeColor)
                .accessibilityIdentifier("settings-color")
                NavigationLink(value: SettingsPage.style) {
                    SettingsRow(title: String(localized: "Interface Style"), symbol: Theme.Icon.style, tint: Theme.Hue.purple, value: styleSummary, look: .oneLine)
                }
                .settingsListRow(SettingsPage.style)
                .accessibilityIdentifier("settings-style")
                #if os(iOS)
                // Merged or Separate (#6332, #4206): where the sidebar layout is built (`NavigationLayout.offered`).
                if NavigationLayout.offered {
                    NavigationLink(value: SettingsPage.navigation) {
                        SettingsRow(title: String(localized: "Sidebar [Appearance]"), symbol: Theme.Icon.sidebar, tint: Theme.Hue.teal,
                                    value: NavigationLayout.effectiveNow(picked: navigation).title, look: .oneLine)
                    }
                    .settingsListRow(SettingsPage.navigation)
                    .accessibilityIdentifier("settings-navigation")
                }
                // How the Agents list draws its agents on iPhone and iPad (#2530); the Mac and Vision Pro keep their look.
                NavigationLink(value: SettingsPage.layout) {
                    SettingsRow(title: String(localized: "Agents List Layout"), symbol: Theme.Icon.listView, tint: Theme.Hue.orange,
                                value: layoutDisplay.display.title, look: .oneLine)
                }
                .settingsListRow(SettingsPage.layout)
                .accessibilityIdentifier("settings-layout-page")
                NavigationLink(value: SettingsPage.conversationLayout) {
                    SettingsRow(title: String(localized: "Interface Layout"), symbol: Theme.Icon.terminal, tint: Theme.Hue.orange, look: .oneLine)
                }
                .settingsListRow(SettingsPage.conversationLayout)
                .accessibilityIdentifier("settings-conversation-layout")
                #endif
                NavigationLink(value: SettingsPage.colorScheme) {
                    SettingsRow(title: String(localized: "Light & Dark"), symbol: Theme.Icon.colorScheme, tint: Theme.Hue.indigo,
                                value: model.colorScheme.title, look: .oneLine)
                }
                .settingsListRow(SettingsPage.colorScheme)
                .accessibilityIdentifier("settings-scheme")
                if AppStyle.current.usesBeautifulUI {
                    BUIListRow(String(localized: "Agent Icon Backdrop")) {
                        IconTile(Theme.Icon.agents, tint: Theme.Hue.teal)
                    } trailing: {
                        BUISegmented(AgentIconPrefs.Backdrop.allCases.map { .init($0, $0.title) }, selection: agentBackdropBinding)
                            .fixedSize()
                    }
                    .accessibilityIdentifier("settings-agent-icon-backdrop")
                } else {
                    LabeledContent {
                        Picker(String(localized: "Agent Icon Backdrop"), selection: agentBackdropBinding) {
                            ForEach(AgentIconPrefs.Backdrop.allCases) { Text($0.title).tag($0) }
                        }
                        .pickerStyle(.segmented)
                        .fixedSize()
                    } label: {
                        Label {
                            Text(String(localized: "Agent Icon Backdrop"))
                        } icon: {
                            ThemedIcon(Theme.Icon.agents)
                        }
                    }
                    .accessibilityIdentifier("settings-agent-icon-backdrop")
                }
                SettingsSwitchRow(title: String(localized: "Hosting Engine Corner Badge"),
                                  detail: String(localized: "Show the hosting runtime icon (Orca, herdr, Paseo, T3 Code) in the bottom corner of Agent icons"),
                                  symbol: Theme.Icon.byApp, tint: Theme.Hue.blue,
                                  accessibilityID: "settings-agent-engine-badge", isOn: $agentEngineBadge)
                #if os(iOS)
                AgentIconSettingsPreview(backdrop: agentBackdropBinding.wrappedValue, badge: agentEngineBadge)
                #endif
                if ComposerGlowPrefs.isAvailable {
                    SettingsSwitchRow(title: String(localized: "Glow While Replying"),
                                      detail: String(localized: "Light up the input box while Persona writes a reply"),
                                      symbol: Theme.Icon.composerGlow, tint: Theme.Hue.purple,
                                      accessibilityID: "settings-composer-glow", isOn: $composerGlow)
                    #if os(iOS)
                    ComposerGlowSettingsPreview(enabled: composerGlow)
                    #endif
                }
                SettingsSwitchRow(title: String(localized: "Reply Animation"),
                                  detail: String(localized: "New replies appear word by word. Off when the system's Reduce Motion is on."),
                                  symbol: Theme.Icon.replyMotion, tint: Theme.Hue.pink,
                                  accessibilityID: "settings-reply-motion", isOn: $replyMotion)
                #if os(iOS)
                ReplyMotionSettingsPreview(enabled: replyMotion)
                SettingsSwitchRow(title: String(localized: "Return Key Sends"),
                                  detail: String(localized: "Send with Return; Shift-Return starts a new line"),
                                  symbol: Theme.Icon.enter, tint: Theme.Hue.blue,
                                  accessibilityID: "settings-return-sends", isOn: $returnSends)
                SettingsSwitchRow(title: String(localized: "Hold to Transcribe Input Box"),
                                  detail: String(localized: "Hold unfocused input box to dictate; release to add to your draft, or slide left to cancel"),
                                  symbol: Theme.Icon.dictate, tint: Theme.Hue.blue,
                                  accessibilityID: "settings-hold-field-to-transcribe", isOn: $holdFieldToTranscribe)
                // A chat's screenshots show the assistant's banner where the top bar is (#9508); not offered where the
                // system has no layer to keep the bar out of a screenshot.
                if ScreenshotBanner.isAvailable {
                    SettingsSwitchRow(title: String(localized: "Persona Banner in Screenshots"),
                                      detail: String(localized: "Screenshots and screen recordings of chats show your assistant's picture and name at the top"),
                                      symbol: Theme.Icon.screenshotBanner, tint: Theme.persona,
                                      accessibilityID: "settings-screenshot-banner", isOn: $screenshotBanner)
                    CaptureHeaderSettingsPreview(enabled: screenshotBanner)
                }
                #endif
            }
            .bareListRow()
        } header: {
            SettingsHeading(String(localized: "Appearance"))
        }
    }

    /// The style, and the text size when it is not the standard one.
    private var styleSummary: String {
        model.textSize == .standard ? model.style.title : String(localized: "\(model.style.title) · Text \(model.textSize.title)")
    }
}

#if os(iOS)
struct SidebarConversationTreeSettingsSection: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let title = String(localized: "Expand tasks & agents in sidebar")
        Section {
            SettingsSwitchRow(
                title: title,
                detail: String(localized: "Show a progress ring while Main chat and unpinned chats are working, and expand their tasks and agents in the sidebar. Off by default. Saved on this device only."),
                symbol: Theme.Icon.sidebar,
                tint: Theme.Hue.teal,
                accessibilityID: "settings-sidebar-conversation-tree",
                isOn: Binding(get: { model.sidebarConversationTreeEnabled }, set: { model.setSidebarConversationTreeEnabled($0) })
            )
            .bareListRow()
            SidebarConversationTreeSettingsPreview(title: title, enabled: model.sidebarConversationTreeEnabled)
        } header: {
            SettingsHeading(String(localized: "Icons & Navigation"))
        }
    }
}
#endif

/// Settings › Appearance › Avatar: Persona's name, face, status dot, logo and home screen icon (its colors are the Theme Color Match Avatar).
struct PersonaSettingsPage: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        SettingsForm {
            Section {
                PersonaPicker()
                    .listRowInsets(EdgeInsets(top: 10, leading: 0, bottom: 10, trailing: 0))
            } footer: {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Text(model.isDemo ? String(localized: "Demo mode only has the default avatar.") :
                        String(localized: "Avatars other than Mochi download from the hub when selected. To use an avatar’s colors, choose Match Avatar under Theme Color."))
                    if !model.isDemo, model.hubFeatures.contains(AvatarUploadsModel.feature) {
                        // The hub makes avatars from images (#2405): how to make one, and how to delete one made that way;
                        // with one that edits them too (#15449), how to edit one.
                        if model.hubFeatures.contains(AvatarUploadsModel.statesFeature) {
                            Text("New from Photo makes an avatar from an image of your own. To change or delete one you made, use the buttons in its corners.")
                        } else {
                            Text("New from Photo makes an avatar from an image of your own. To delete one you made, use the delete button in its corner.")
                        }
                    }
                    if let failure = model.appIcon.failure {
                        Text(failure).foregroundStyle(Theme.danger)
                    }
                    Text("Every avatar uses the default Home Screen icon. Older alternate icons reset to the default.")
                        // The icon on now, or that the system cannot switch it here (AppIconTests).
                        .accessibilityValue(model.appIcon.available ? model.appIcon.current.rawValue : "unavailable")
                        .accessibilityIdentifier("persona-icon-note")
                }
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Avatar"))
        .navigationBarTitleDisplayMode(.inline)
    }
}

/// Settings › Appearance › Theme Color: the sample of the look and the colors.
struct ThemeColorSettingsPage: View {
    var body: some View {
        SettingsForm {
            Section {
                ThemeColorPicker()
                    .listRowInsets(EdgeInsets(top: 10, leading: 0, bottom: 10, trailing: 0))
            } footer: {
                Text("Buttons, links, selections and your own bubbles use the theme color; Clay and Island use a light tint of it for the background. “Match Interface Style” uses each style's own colors.")
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Theme Color"))
        .navigationBarTitleDisplayMode(.inline)
    }
}

/// Settings › Appearance › Interface Style: the style and the text size.
struct StyleSettingsPage: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        SettingsForm {
            Section {
                StylePicker()
                    .listRowInsets(EdgeInsets(top: 10, leading: 0, bottom: 10, trailing: 0))
            } footer: {
                Text("Changes how sheets, cards, buttons, fonts and chat components look across the whole app, including Lark pages in the Inbox.")
            }
            Section {
                Group {
                    if AppStyle.current.usesBeautifulUI {
                        BUIListRow(String(localized: "Text Size")) {
                            IconTile(Theme.Icon.textSize, tint: Theme.Hue.gray)
                        } trailing: {
                            BUISegmented(TextSize.allCases.map { .init($0, $0.title) },
                                         selection: Binding(get: { model.textSize }, set: { model.textSize = $0 }))
                                .fixedSize()
                        }
                    } else {
                        LabeledContent("Text Size") {
                            Picker("Text Size", selection: Binding(get: { model.textSize }, set: { model.textSize = $0 })) {
                                ForEach(TextSize.allCases) { Text($0.title).tag($0) }
                            }
                            .pickerStyle(.segmented)
                            .fixedSize()
                        }
                    }
                }
                .accessibilityIdentifier("text-size")
            } footer: {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Text("One step smaller or larger than the system's Text Size.")
                    Text("Buttons and bars stop growing at the system's Extra Extra Extra Large size; messages and other reading text keep growing.")
                }
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Interface Style"))
        .navigationBarTitleDisplayMode(.inline)
    }
}

#if DEBUG
/// `probe.scheme` (`-probes YES`): the choice and the look the page is actually drawn in (ColorSchemeIconTests).
private struct SchemeProbe: ViewModifier {
    let choice: ColorSchemeChoice
    @Environment(\.colorScheme) private var shown

    func body(content: Content) -> some View {
        content.screenProbe("scheme", Value(choice: choice.rawValue, shown: shown == .dark ? "dark" : "light"))
    }

    struct Value: Encodable, Equatable {
        var choice: String
        var shown: String
    }
}
#endif

/// Settings › Appearance › Light & Dark: Match System / Light / Dark (`ColorSchemeChoice`), the system's own inline picker.
struct ColorSchemeSettingsPage: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        List {
            Section {
                Picker("Light & Dark", selection: Binding(get: { model.colorScheme }, set: { model.colorScheme = $0 })) {
                    ForEach(ColorSchemeChoice.allCases) { c in
                        Label { Text(c.title).lineLimit(1) } icon: { ThemedIcon(c.symbol) }
                            .tag(c)
                            .accessibilityIdentifier("scheme-\(c.rawValue)")
                    }
                }
                .pickerStyle(.inline)
                .labelsHidden()
            } footer: {
                Text("With Match System, the app switches when your phone switches between light and dark. Pick Light or Dark and the app stays that way; with the default Mochi avatar, the Home Screen icon also switches to the light or dark one (the system asks once). The Dynamic Island, Lock Screen Live Activities, widgets and Apple Watch still follow the system.")
            }
        }
        .themedGroupedPage()
        #if DEBUG
        .modifier(SchemeProbe(choice: model.colorScheme))
        #endif
        .navigationTitle("Light & Dark")
        .navigationBarTitleDisplayMode(.inline)
    }
}
