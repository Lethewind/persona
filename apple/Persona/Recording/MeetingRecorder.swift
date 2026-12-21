#if os(iOS)
import AVFoundation
import Foundation
import OSLog
import UIKit
import UserNotifications

/// "We're meeting now, record it" in one step (docs/apple/recording.md「Meeting recordings」): Record, the one name for it
/// in the drawer, on the Recordings page, in the home screen's menu, the Control and Siri / Shortcuts / the Action button
/// (#5243). Names the recording after the calendar event happening now, turns a running recording into a note or back
/// into a meeting, keeps the Live Activity in step, picks a recording a call paused up again when the app comes back, and
/// holds the app open after a stop in the background until the last text is transcribed and sent.
@MainActor final class MeetingRecorder {
    static let shared = MeetingRecorder()

    /// The language a recording starts in (`RecordingDefaults`): the Recordings page's picker remembers it.
    static var locale: String { UserDefaults.standard.string(forKey: RecordingDefaults.localeKey) ?? RecordingDefaults.locale }

    /// The microphone was never allowed: the app has to be in front to ask.
    static var needsForeground: Bool { AVAudioApplication.shared.recordPermission != .granted }
    static var inForeground: Bool { UIApplication.shared.applicationState == .active }

    private let capture = RecordingCapture.shared
    private var started = false
    private let log = Logger(subsystem: "persona", category: "meeting-recorder")

    /// From `PhoneRecordingReceiver.start` at launch.
    func start() {
        guard !started else { return }
        started = true
        RecordingActivity.shared.start()
        // A calendar meeting's reminder a minute before it starts (#8731 G2).
        MeetingReminders.shared.start()
        MinutesRelay.shared.start()
        capture.onInterruptionNotResumed = { MeetingRecorder.notifyPaused() }
        // However a meeting stops: nothing more is said in it, and its questions go (#2981); its call and Talk end
        // (#3862 phase 4).
        capture.onStopping = { id in
            MeetingAsk.shared.ended(id)
            MeetingCall.shared.ended(id)
            // The audio socket says `end` after the last audio, and hub-mode time ends here (#3862 phase 5).
            MeetingTranscription.shared.ended(id, at: RecordingCapture.shared.timeline)
        }
        MeetingLive.shared.start()
        // The segment length follows what the meeting being recorded may send (#3862 phase 2).
        RecordingSync.shared.onSegments = { MeetingRecorder.shared.followSegments($0) }
        // An upload the hub answered `"stop": true` (#22551): the meeting ends here too (#22604).
        RecordingSync.shared.onHubStopped = { MeetingRecorder.shared.stopFromHub($0) }
        // The room of every upload 200 of a room meeting (#3862).
        MeetingConversation.shared.start()
        // Meeting photos a relaunch left on their way (#3862 phase 3): they go on uploading.
        MeetingPhotos.shared.start()
        // The meeting call and Talk follow the room meeting being recorded (#3862 phase 4).
        MeetingCall.shared.start()
        // Hub transcription (#3862 phase 5): the mode of every upload's 200, the uplink, the gaps after a meeting.
        MeetingTranscription.shared.start()
        // A call that ended while the app was away (or never said so): coming back carries on, unless another app's audio
        // (a VoIP call without CallKit, still going) holds the route: taking the session would cut into that call.
        NotificationCenter.default.addObserver(forName: UIApplication.didBecomeActiveNotification, object: nil, queue: .main) { @Sendable _ in
            Task { @MainActor in
                guard !AudioSessionBroker.shared.isOtherAudioPlaying else { return }
                RecordingCapture.shared.resumeAfterInterruption()
            }
        }
    }

    enum Outcome: Equatable {
        case started
        /// Something records already (this one or a note): left alone.
        case alreadyRecording
        case failed(String)
    }

    /// Starts a meeting recording named after the calendar event happening now (a dated "Meeting" without one). In front
    /// (`inForeground`), the Recordings page opens (unless the caller opened it: `openPage`), and the calendar is asked
    /// for once if it never was, after the recording has begun, so the prompt costs no seconds of the meeting.
    /// `attendance`: Persona's part (#2981), as picked on the Recordings page; nil (the + list, the home screen's menu,
    /// Siri, the Control, the Action button) starts with the hub's default role and the session picked last that isn't the
    /// main chat, else off (`MeetingAttendees.defaultAttendance`), or, with the meeting conversation, as a room meeting in
    /// the default role, not private (`MeetingAttendees.startAttendance`).
    @discardableResult
    /// `event`: the calendar meeting it is for (the Meetings home's Upcoming row), else the one on now; `title`: the name
    /// typed on the quick start (#8731), kept over the calendar's.
    func startMeeting(inForeground: Bool, openPage: Bool? = nil, attendance: RecordingAttendance? = nil,
                      event: RecordingMeeting? = nil, title: String? = nil) async -> Outcome {
        // The hub's recording module is off (#15214): nothing new starts, said plainly, from every way in that lands here
        // (the + list, the Home Screen's menu and widgets, Siri and Shortcuts, the Control, the Action button, a
        // reminder's Start). One that already records is left to the lines below: its page opens, as before.
        if capture.state == .idle, let refusal = Self.startRefusal(RecordingModule.allowance) {
            if inForeground { AppModel.shared.toast = Toast(refusal) }
            return .failed(refusal)
        }
        // A live system call keeps its audio session (docs/apple/calls.md): refused with a note, nothing opens, the call
        // goes on. The + list, the home screen's menu, Siri and the Control land here; the Recordings page's own start
        // says it under its button (`RecordingCapture.callGate`).
        if let refusal = capture.callGate() {
            if inForeground { AppModel.shared.toast = Toast(refusal) }
            return .failed(refusal)
        }
        if openPage ?? inForeground { Self.openRecordings() }
        guard capture.state == .idle else { return .alreadyRecording }
        var meeting: RecordingMeeting
        if let event { meeting = event } else { meeting = await MeetingCalendar.meetingOffMain() ?? RecordingMeeting() }
        if let typed = title.map(RecordingTitle.cleaned), !typed.isEmpty { meeting.title = typed }
        let picked = attendance != nil
        let attendance = attendance ?? MeetingAttendees.startAttendance(AppModel.shared)
        // A room meeting's engine carries a meeting call's player (#3862 phase 4); one that starts taking part asks for the
        // system's echo cancellation now, for the whole recording (never on the simulator, where it doesn't run).
        await capture.start(locale: Self.locale, input: RecordingInput.chosen, title: meeting.title ?? "", meeting: meeting,
                            playsAloud: attendance.sentRole.speaks, shortSegments: attendance.shortSegments(roomMissing: false),
                            meetingCall: attendance.room, echoCancellation: Self.echoCancellation(attendance))
        guard capture.state == .recording, let id = capture.recordingID else {
            return .failed(capture.error ?? String(localized: "Can't open the microphone. Try again later."))
        }
        // A room meeting (#3862) keeps its attendance whatever the role: every upload carries `room` (`off` included),
        // so the hub has it at once. Nothing to remember: it has no attending session.
        if attendance.room {
            RecordingLibrary.shared.change(id) { $0.attendance = attendance }
            RecordingSync.shared.attendanceChanged(id)
        } else if attendance.sentRole.attends {
            // Off (or nobody chosen to attend, #3862) leaves the recording exactly as it was before attendance existed.
            // Attending, the hub hears of it at once.
            RecordingLibrary.shared.change(id) { $0.attendance = attendance }
            // Only a pick is remembered: a start with the default keeps the one picked last.
            if picked { MeetingAttendees.remember(attendance.key, title: attendance.sessionTitle) }
            RecordingSync.shared.attendanceChanged(id)
        }
        RecordingActivity.shared.refresh()
        // The meeting on now needs no reminder of itself.
        MeetingReminders.shared.refresh()
        Haptics.success()
        // Not awaited: an intent must not wait on the user answering the calendar prompt.
        if inForeground, meeting.eventID == nil, MeetingCalendar.canAsk {
            Task {
                guard await MeetingCalendar.requestAccess(), let found = await MeetingCalendar.meetingOffMain() else { return }
                RecordingLibrary.shared.change(id) { entry in
                    if entry.title.isEmpty { entry.title = found.title ?? "" }
                    entry.meeting = found
                }
            }
        }
        return .started
    }

    /// Why a recording can't start on this hub, in the words Siri, Shortcuts and a toast say; nil when it can. With the
    /// hub's recording module off (#15214) a local recording could never sync, so none starts.
    nonisolated static func startRefusal(_ recording: RecordingAllowance) -> String? {
        recording.offersWrites ? nil : String(localized: "Meeting recording is off on this hub.")
    }

    /// Whether the Live Activity's and the Lock Screen's buttons that change a running recording through the hub (Ask
    /// Persona, Talk, Persona's role, Bookmark) still act: not with the hub's recording module off (#15214). Stop and
    /// Pause always act: a recording that runs must be stoppable.
    nonisolated static func changesOffered(_ recording: RecordingAllowance) -> Bool { recording.offersWrites }

    /// Whether a meeting asks for the system's echo-cancelled input as it starts (#3862 phase 4, decision 8): a room
    /// meeting that starts taking part; never switched while it records, so a later change of role keeps what it began
    /// with. Not on the simulator: voice processing doesn't run there (docs/assistant/voice.md 6.4).
    static func echoCancellation(_ attendance: RecordingAttendance) -> Bool {
        attendance.room && attendance.sentRole == .participant && !VoiceCapture.simulator
    }

    /// The experiment of #8731 B2 (Settings › Meetings › Experimental, off by default): turning the speaker on while a room
    /// meeting records turns the system's echo cancellation on too, which stops the microphone for a moment. Until a phone
    /// has measured that moment and how far-off voices sound with it, echo cancellation otherwise comes only as a meeting
    /// starts taking part (`echoCancellation`).
    nonisolated static let echoWithSpeakerKey = "meeting.echoCancellationWithSpeaker"

    /// Whether turning the speaker on now turns echo cancellation on: the experiment is on, and not on the simulator,
    /// where voice processing doesn't run.
    nonisolated static func echoWithSpeaker(speaks: Bool, experiment: Bool, simulator: Bool) -> Bool {
        speaks && experiment && !simulator
    }

    /// Persona answers out loud from now on, or not (`RecordingCapture.setPlaysAloud`); out loud, with the experiment on,
    /// the room meeting's echo cancellation comes on too (`RecordingCapture.turnOnEchoCancellation`), after the change is
    /// drawn: the engine's restart takes a moment, and the speaker answers the tap first.
    private func setSpeaks(_ on: Bool) {
        capture.setPlaysAloud(on)
        let experiment = DeviceFeatureChannel.on(Self.echoWithSpeakerKey, feature: DeviceFeatureChannel.echoWithSpeaker)
        guard Self.echoWithSpeaker(speaks: on, experiment: experiment, simulator: VoiceCapture.simulator) else { return }
        // A few frames later, so the tap's new state is on screen before the main actor is busy with the engine (a main
        // queue block can run before the frame it follows is drawn).
        Task { [capture] in
            try? await Task.sleep(for: .milliseconds(50))
            capture.turnOnEchoCancellation()
        }
    }

    /// The activity's Talk and Done (#3862 phase 4): `open` is what the button showed (Talk: true, Done: false; nil from an
    /// activity drawn before it said). Talk opens a talk window, Done ends the open span; a tap that no longer matches
    /// what is open does nothing (`MeetingCallRule.activityTap`).
    func talk(recordingID: String?, open: Bool?) {
        guard Self.changesOffered(RecordingModule.allowance) else { return }
        guard let id = capture.recordingID, recordingID == nil || recordingID == id.uuidString else { return }
        MeetingCall.shared.activityTap(id, open: open)
        Haptics.tap()
    }

    /// Stops the recording (the activity's Stop: `id` is the one it shows; a stale one stops nothing).
    func stop(recordingID: String?) {
        guard let id = capture.recordingID, recordingID == nil || recordingID == id.uuidString else { return }
        _ = capture.stop()
        finishInBackground(id)
    }

    /// The activity's Ask Persona: asks about what was just said.
    func ask(recordingID: String?) {
        guard Self.changesOffered(RecordingModule.allowance) else { return }
        guard let id = capture.recordingID, recordingID == nil || recordingID == id.uuidString,
              let entry = RecordingLibrary.shared.entry(id) else { return }
        MeetingAsk.shared.ask(entry)
        Haptics.tap()
    }

    /// Persona's part in the meeting being recorded changes (the page's picker; the activity's Turn Off): from now on the
    /// role applies, and the hub hears of it before any more lines or questions go. False when it would attend a meeting
    /// with nobody chosen to (no session named, the main chat not picked, none picked before that isn't the main chat):
    /// it stays off, never falling to the main chat (#3862), and the page opens the attendee picker.
    @discardableResult
    func setRole(_ role: MeetingAttendance, recordingID: String?) -> Bool {
        guard Self.changesOffered(RecordingModule.allowance) else { return true }
        guard let id = capture.recordingID, recordingID == nil || recordingID == id.uuidString,
              let entry = RecordingLibrary.shared.entry(id), entry.isMeeting, entry.source == .phone else { return true }
        // Persona out of the meeting: its room keeps following it where the meeting started with the notes role (#8851).
        let role = role.answers ? role : entry.attendance?.outRole ?? .off
        guard (entry.attendance?.sentRole ?? .off) != role else { return true }
        let at = capture.timeline
        // A room meeting (#3862) keeps its room, photos and private mark, and has no attending session to look up.
        if entry.attendance?.room == true {
            RecordingLibrary.shared.change(id) { e in
                guard var a = e.attendance else { return }
                a.turn(role, at: at, now: .now)
                e.attendance = a
            }
            setSpeaks(role.speaks)
            followSegments(id)
            if !role.speaks { MeetingSpeaker.shared.stop() }
            RecordingSync.shared.attendanceChanged(id)
            return true
        }
        // Turned on with nobody chosen yet: the session picked last that isn't the main chat, attending from now (what
        // came before is not sent); none, and it stays off until the owner picks.
        let lastPicked = role.attends ? MeetingAttendees.preferred(AppModel.shared) : nil
        guard let next = MeetingAttendees.turned(entry.attendance, to: role, at: at, lastPicked: lastPicked) else { return false }
        RecordingLibrary.shared.change(id) { $0.attendance = next }
        setSpeaks(role.speaks)
        if !role.speaks { MeetingSpeaker.shared.stop() }
        RecordingSync.shared.attendanceChanged(id)
        return true
    }

    /// The segment length of the recording being made follows what it may send (#3862 phase 2,
    /// `RecordingAttendance.shortSegments`): 15 seconds while Persona attends a meeting started with the live view and its
    /// lines go to the room, else the usual length. After every save of it (its role, Meeting / Note, the phone stopping
    /// attending) and every change of `RecordingSync.roomMissing` (`RecordingSync.onSegments`); the capture changes
    /// nothing when the length stays.
    func followSegments(_ id: UUID) {
        guard capture.recordingID == id else { return }
        let entry = RecordingLibrary.shared.entry(id)
        let missing = RecordingSync.shared.roomMissing.contains(id)
        capture.setShortSegments(entry?.isMeeting == true && entry?.attendance?.shortSegments(roomMissing: missing) == true)
    }

    /// The live sheet's Meeting / Note (#5243): the recording being made becomes a note (`kind: note`, no minutes; Persona
    /// goes off and stops speaking) or a meeting again (named after the calendar event on now when it has no name yet, and
    /// Persona's part as a fresh start would get it, from now on). What was said before stays the recording's transcript
    /// either way; live lines go only from a stretch Persona attends, as ever. The hub hears of it at once.
    func setMeeting(_ on: Bool, recordingID: UUID) async {
        let library = RecordingLibrary.shared
        guard capture.recordingID == recordingID, let entry = library.entry(recordingID), entry.source == .phone,
              entry.isMeeting != on else { return }
        let named = on ? await MeetingCalendar.meetingOffMain() : nil
        // The calendar is read off the main actor: meanwhile the recording may have stopped, or been switched already.
        guard capture.recordingID == recordingID, library.entry(recordingID)?.isMeeting == !on else { return }
        let start = on ? MeetingAttendees.startAttendance(AppModel.shared) : RecordingAttendance(role: .off)
        let at = capture.timeline
        // Hub mode (phase 5): the uplink stops at `at` now, in the same step hub-mode time ends there, so no tap buffer of
        // the Note reaches the hub while the switch's observers catch up.
        if !on { MeetingTranscription.shared.becameNote(recordingID, at: at) }
        library.change(recordingID) { $0 = Self.switched($0, meeting: on, at: at, named: named, start: start) }
        let speaks = library.entry(recordingID).map { $0.isMeeting && $0.attendance?.sentRole.speaks == true } ?? false
        setSpeaks(speaks)
        followSegments(recordingID)
        if !speaks { MeetingSpeaker.shared.stop() }
        // Live lines and questions wait for the hub to have it as it is now (`attendanceSettled`): a mark stored while it
        // was this meeting before counts for nothing.
        RecordingSync.shared.reupload(recordingID)
        RecordingActivity.shared.refresh()
    }

    /// `entry` turned into a meeting (`on`) or a note at `at` on its clock (`setMeeting`; pure, for the tests). `named`:
    /// the calendar's event on now; `start`: the attendance a start would get now (`MeetingAttendees.startAttendance`).
    static func switched(_ entry: RecordingEntry, meeting on: Bool, at: Double, named: RecordingMeeting?,
                         start: RecordingAttendance) -> RecordingEntry {
        var e = entry
        guard e.isMeeting != on else { return e }
        if on {
            let meeting = named ?? RecordingMeeting()
            if e.title.isEmpty { e.title = meeting.title ?? "" }
            e.meeting = meeting
            let attendance = MeetingAttendees.resumed(e.attendance, start: start, at: at)
            // As at a start: a meeting Persona stays out of (off, no room) carries no attendance, so its uploads are as
            // they were before attending existed.
            if e.attendance != nil || attendance.room || attendance.sentRole.attends { e.attendance = attendance }
        } else {
            // `kind: note` and no attendance on the upload (`RecordingUpload.attendance`): the hub turns Persona off and
            // writes no minutes. The attendance stays, off: the live log the hub already has, the stretches Persona spoke
            // in (kept out of the transcript), and a room meeting's room, which it never leaves.
            e.meeting = nil
            e.attendance?.set(.off, at: at)
            // Hub mode (phase 5): the Note's audio stays on the phone, so hub-mode time ends here.
            e.attendance?.closeHubTime(at: at)
        }
        return e
    }

    /// The meeting page's Private Meeting switch (#3862): `PUT …/private`; the mark the hub stored. Throws `APIError`.
    @discardableResult
    func setPrivate(_ value: Bool, recordingID: UUID) async throws -> Bool {
        try await MeetingConversation.shared.setPrivate(recordingID, value)
    }

    /// Another session attends the meeting being recorded, or the first one, picked before Persona is turned on (the
    /// picker `setRole`'s false opens): the role is left as it is. The main chat attends only this way (`mainPicked`).
    func setSession(_ candidate: MeetingAttendees.Candidate, recordingID: UUID) {
        guard capture.recordingID == recordingID, RecordingLibrary.shared.entry(recordingID)?.attendance?.room != true else { return }
        // Never the main chat on a hub with the meeting conversation, even for a meeting begun before it had one (#3862).
        if candidate.main, MeetingAttendees.conversation(AppModel.shared) { return }
        RecordingLibrary.shared.change(recordingID) { e in
            e.attendance = MeetingAttendees.choose(candidate, in: e.attendance ?? RecordingAttendance(role: .off))
        }
        MeetingAttendees.remember(candidate.main ? nil : candidate.key, title: candidate.title)
        RecordingSync.shared.attendanceChanged(recordingID)
    }

    func addMark(recordingID: String?) {
        guard Self.changesOffered(RecordingModule.allowance) else { return }
        guard let id = capture.recordingID, recordingID == nil || recordingID == id.uuidString else { return }
        capture.addMark()
        Haptics.tap()
    }

    /// Stopped while the app is away (the Lock Screen's Stop): the audio session ends, and with it the app's right to run.
    /// Hold on (30 s at most) for the last segment's text and its upload, so the minutes don't wait for the app's next launch.
    func finishInBackground(_ id: UUID) {
        guard !Self.inForeground else { return }
        AppDelegate.inBackground("recording-finish", done: {}) {
            for _ in 0..<30 {
                try? await Task.sleep(for: .seconds(1))
                let done = await MainActor.run { () -> Bool in
                    guard let entry = RecordingLibrary.shared.entry(id) else { return true }
                    let sync = RecordingSync.shared.status(entry)
                    return RecordingTranscription.shared.current != id && entry.transcribedAll && sync != .pending && sync != .uploading
                }
                if done { break }
            }
        }
    }

    /// The Recordings page in front: the iPhone's shell or the iPad's sidebar pushes it on the Persona page (the old tabs
    /// have no route there; the recording runs anyway). Launched by the home screen's menu or a Control, the app has no
    /// shell yet: it tries again for a few seconds.
    /// `askingEnd`: a meeting's End on the Lock Screen or in the Dynamic Island (#8731 V4, `RecordingLink.end`): its page
    /// asks "End the Meeting?" once it shows.
    static func openRecordings(askingEnd: String? = nil) {
        // A sheet swiped away on the page already in front comes back (`recordingLiveSheet`). The End asks only for the
        // recording running now: an older activity's tap never asks later, on another page. The capture is read only for
        // an End: made on first use, it recovers what an earlier run left open, and every other open stays as it was.
        let asking = askingEnd.flatMap { id in RecordingCapture.shared.recordingID?.uuidString.lowercased() == id ? id : nil }
        RecordingLivePresenter.shared.open(askingEnd: asking)
        showRecordings()
    }

    /// The minutes push (#3862 phase 6): Recordings, with the meeting's one thread (`MeetingPage` after mode) pushed over it
    /// once the page is on screen (`MeetingPageOpener`). Not the live sheet: the push is about a meeting that ended, and
    /// with another recording running the sheet doesn't present itself as the page appears (`holdOnAppear`), so it
    /// doesn't cover that meeting; the now-recording card is the way back to it.
    static func openMeeting(_ id: UUID) {
        RecordingLivePresenter.shared.holdOnAppear()
        MeetingPageOpener.shared.open(id)
        showRecordings()
    }

    private static func showRecordings() {
        let model = AppModel.shared
        model.shellSettings = false
        model.selectedTab = .assistant
        if !route(model) {
            Task {
                for _ in 0..<10 {
                    try? await Task.sleep(for: .milliseconds(500))
                    if route(model) { return }
                }
            }
        }
    }

    private static func route(_ model: AppModel) -> Bool {
        if let shell = model.tabRouter as? ShellState {
            shell.show(.recordings)
            shell.drawer.close()
            return true
        }
        if let pad = model.tabRouter as? PadRouter {
            pad.show(.recordings)
            return true
        }
        return false
    }

    /// The system ended a call but the recording could not pick up again in the background: say so, since nothing else will.
    static func notifyPaused() {
        guard !inForeground else { return }
        let content = UNMutableNotificationContent()
        content.title = String(localized: "Recording Paused")
        content.body = String(localized: "A call or another app paused the recording. Open Persona to continue it.")
        content.sound = .default
        content.userInfo = [RecordingLink.notificationKey: true]
        UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: "recording-paused", content: content, trigger: nil))
    }

    /// A watch recording's first segment or end arrived: one made during a calendar event is that meeting's, named after
    /// it (the watch has no calendar); a meeting started on the watch keeps being one without an event. Recordings
    /// already named or matched stay as they are.
    static func tagWatchRecording(_ id: UUID, at date: Date) {
        guard let entry = RecordingLibrary.shared.entry(id), entry.meeting?.eventID == nil, entry.meeting?.title == nil,
              entry.title.isEmpty, let meeting = MeetingCalendar.meeting(at: date) else { return }
        RecordingLibrary.shared.change(id) { entry in
            entry.title = meeting.title ?? ""
            entry.meeting = meeting
        }
    }
}
#endif
