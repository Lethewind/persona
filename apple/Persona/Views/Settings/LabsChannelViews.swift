import SwiftUI

/// The feature channel in **Settings › Labs** (docs/architecture/feature-channels.md, #35609): how early this assistant
/// turns on new features. The manager decides what is on; this page shows its decision and writes the owner's
/// choices, after a full-page confirmation for a channel switch.
enum FeatureChannelText {
    /// The hub names it while its default manager stores a channel.
    static let capability = "feature_channels"

    static func name(_ channel: String) -> String {
        switch channel {
        case "beta": String(localized: "Early Access [Feature Channel]")
        case "dev": String(localized: "In Development [Feature Channel]")
        default: String(localized: "Stable [Feature Channel]")
        }
    }

    /// A feature's stage mark; none once it is stable.
    static func stage(_ decision: FeatureDecision?) -> FeatureStageMark? {
        switch decision?.stage {
        case "beta": FeatureStageMark(text: name("beta"), inDevelopment: false)
        case "dev": FeatureStageMark(text: name("dev"), inDevelopment: true)
        default: nil
        }
    }

    /// What a feature does when nobody chose, by its stage.
    static func defaultRule(_ decision: FeatureDecision?) -> String? {
        switch decision?.stage {
        case "beta": String(localized: "Default: off on Stable, on with Early Access. [Settings Labs]")
        case "dev": String(localized: "Default: on only with In Development. [Settings Labs]")
        default: nil
        }
    }

    static var ownChoice: String { String(localized: "Set by You [Settings Labs]") }
}

/// A Labs feature's stage, under its name.
struct FeatureStageMark: Equatable {
    var text: String
    var inDevelopment: Bool
}

/// A feature this iPhone shows: the experiments Labs lists, and this device's own two. A device experiment the device
/// chose itself does not follow the channel, so a switch leaves it out.
struct IPhoneLabFeature: Identifiable {
    let id: String
    let title: String
    /// The device's own choice, for this device's experiments.
    let deviceKey: String?

    static var all: [IPhoneLabFeature] {
        var out = LabExperiment.allCases.map { IPhoneLabFeature(id: $0.featureID, title: $0.title, deviceKey: nil) }
        #if os(iOS)
        out.append(IPhoneLabFeature(id: DeviceFeatureChannel.nativeTerminal,
                                    title: String(localized: "Native Terminal Rendering [Settings Labs]"), deviceKey: TerminalPrefs.nativeVT))
        out.append(IPhoneLabFeature(id: DeviceFeatureChannel.echoWithSpeaker,
                                    title: String(localized: "Echo Cancellation with the Speaker"), deviceKey: MeetingRecorder.echoWithSpeakerKey))
        #endif
        return out
    }

    /// The features among `ids` a channel switch changes here, in `ids`' order.
    static func changed(_ ids: [String]) -> [IPhoneLabFeature] {
        let known = all
        return ids.compactMap { id in known.first { $0.id == id } }
            .filter { $0.deviceKey.map { !DeviceFeatureChannel.chosen($0) } ?? true }
    }

    /// How many features still being tried are on here.
    @MainActor static func earlyOn(_ page: LabsSettingsModel) -> Int {
        all.filter { feature in
            guard let decided = page.decision(feature.id), decided.stage == "beta" || decided.stage == "dev" else { return false }
            if let key = feature.deviceKey { return DeviceFeatureChannel.on(key, feature: feature.id) }
            return decided.effective == true
        }.count
    }
}

/// The channel a switch would move to, while its confirmation is open.
struct FeatureChannelTarget: Identifiable, Hashable {
    let channel: String
    var id: String { channel }
}

/// **New Features** at the top of Labs: the channel, and what it turns on. Choosing another opens its confirmation.
struct FeatureChannelSection: View {
    let page: LabsSettingsModel
    @Binding var confirming: FeatureChannelTarget?

    var body: some View {
        if let channel = page.channel {
            Section {
                Picker(String(localized: "New Features [Settings Labs]"), selection: Binding(
                    get: { channel },
                    set: { target in if target != channel { confirming = FeatureChannelTarget(channel: target) } }
                )) {
                    ForEach(page.channelsOffered, id: \.self) { Text(FeatureChannelText.name($0)).tag($0) }
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .disabled(page.writingFeatures)
                .accessibilityIdentifier("settings.labs.channel")
            } header: {
                SettingsHeading(String(localized: "New Features [Settings Labs]"))
            } footer: {
                Text(footer(channel))
            }
        }
    }

    private func footer(_ channel: String) -> String {
        guard channel != "stable" else {
            return String(localized: "Finished features turn on by themselves. Choices you make below stay. [Settings Labs]")
        }
        let count = IPhoneLabFeature.earlyOn(page)
        return String(localized: "Features still being tried that are on: \(count). Choices you make below stay. [Settings Labs]")
    }
}

/// The full-page confirmation before a channel switch: what it turns on and off, marking those that use model quota,
/// and one Switch button at the bottom.
struct FeatureChannelConfirmPage: View {
    let page: LabsSettingsModel
    let target: String
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        let change = page.changes(to: target)
        let on = IPhoneLabFeature.changed(change?.on ?? [])
        let off = IPhoneLabFeature.changed(change?.off ?? [])
        SettingsForm {
            Section {
                Text("Features you set yourself stay as they are. You can switch back anytime. [Settings Labs]")
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
            }
            if !on.isEmpty {
                Section {
                    ForEach(on) { row($0) }
                } header: {
                    SettingsHeading(String(localized: "Turns On (\(on.count)) [Settings Labs]"))
                }
            }
            if !off.isEmpty {
                Section {
                    ForEach(off) { row($0) }
                } header: {
                    SettingsHeading(String(localized: "Turns Off (\(off.count)) [Settings Labs]"))
                }
            }
        }
        .accessibilityIdentifier("settings.labs.channelConfirm")
        .themedGroupedPage()
        .detailTitle(String(localized: "Switch to \(FeatureChannelText.name(target))? [Settings Labs]"))
        .safeAreaInset(edge: .bottom) {
            Button {
                Task { if await page.setChannel(target) { dismiss() } }
            } label: {
                Group {
                    if page.writingFeatures { ProgressView() } else { Text("Switch [Feature Channel]").buttonLabelLine() }
                }
                .frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
            .disabled(page.writingFeatures)
            .padding(.horizontal, Theme.Space.l)
            .padding(.bottom, Theme.Space.s)
            .accessibilityIdentifier("settings.labs.channelSwitch")
        }
    }

    private func row(_ feature: IPhoneLabFeature) -> some View {
        HStack(spacing: Theme.Space.s) {
            Text(feature.title)
                .frame(maxWidth: .infinity, alignment: .leading)
            if page.decision(feature.id)?.cost == "model" {
                Label(String(localized: "Uses Model Quota [Settings Labs]"), systemImage: Theme.Icon.persona)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.cautionText)
            }
        }
        // The row's line starts under its name, not under the model-quota mark.
        .alignmentGuide(.listRowSeparatorLeading) { $0[.leading] }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("settings.labs.channelChange." + feature.id)
    }
}

/// A Labs feature's details, folded: where it applies, when it takes effect and how to go back, then its default and,
/// for a choice the owner made, the way back to it.
struct LabFeatureDetails: View {
    let scope: String
    let activation: String
    let rollback: String
    var rule: String? = nil
    var backToDefault: (() -> Void)? = nil
    var accessibilityID: String = ""
    @State private var open = false

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            DisclosureButton(kind: .details, open: open, identifier: accessibilityID + ".details") { open.toggle() }
            if open {
                LabsSettingNotes(scope: scope, activation: activation, rollback: rollback)
                if let rule {
                    Text(rule)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                if let backToDefault {
                    Button(action: backToDefault) {
                        Label(String(localized: "Back to Default [Settings Labs]"), systemImage: Theme.Icon.undo).lineLimit(1)
                    }
                    .accessibilityIdentifier(accessibilityID + ".default")
                }
            }
        }
    }
}

/// A feature the manager kept on its previous version once its new one became standard, with the way to the new one.
struct KeptPreviousNotice: View {
    let useNew: () -> Void
    var accessibilityID: String = ""

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            Text("The new version is now standard. You're still on the previous one. [Settings Labs]")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, alignment: .leading)
            Button(String(localized: "Use the New Version [Settings Labs]"), action: useNew)
                .font(Theme.Font.caption)
                .accessibilityIdentifier(accessibilityID + ".useNew")
        }
    }
}
