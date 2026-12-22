import Foundation

/// The voice's jitter buffer (#4430). The extension relays the upstream's audio as it comes, and a piece that reaches the
/// player after the one before it finished leaves a gap: scheduled the moment it arrived, the voice played a couple of
/// syllables, stopped, and went on. So when nothing is playing, the pieces are held until a lead of them has gathered,
/// or the first has waited long enough (a short reply, the tail of one), and go to the player together; while it plays,
/// each goes straight behind the last. A service that sends faster than it plays fills the lead almost at once.
///
/// The lead grows when the voice stalls (#12922). The measured service sends a reply in 384 ms pieces, about four times
/// faster than it plays, so `lead` costs nothing on a link that keeps up; but a single piece is more than the lead, so
/// on a link that carries a little less than the voice every piece played on its own with a gap after it. A player that
/// runs dry mid-reply (the next piece comes within `stallWindow` of the last one finishing) raises the lead step by step
/// (`raisedLeads`): a few longer pauses instead of one per piece, and the next replies start with that much in hand.
/// It comes down again a step at a time (#33179): after `calmToLower` replies in a row that neither ran dry nor came slow
/// and never needed the part of the lead above the step below (`calm`), a link that recovered stops paying for it. While a raised lead gathers, what is held plays once nothing more has come for `quiet`, so a
/// short reply or the tail of one does not wait out the whole lead.
///
/// Whether the player ran dry is read off its render position (`VoicePlayerClock`, #13963), never its completions:
/// `.dataPlayedBack` comes an output latency and a hop to the main actor after the player rendered a buffer, longer on a
/// phone than the 25–45 ms gap a link at 90–94 % of the voice leaves after each piece. Such a piece was taken for one
/// joining a voice still playing: it went straight on, the gap was heard, and nothing counted it, so the lead never
/// grew. Less than `floor` left counts as run dry too: the piece would reach the player too late. Each reply's arrival is
/// measured (`VoiceReply`), and one that came slower than it plays raises the lead for the next before it runs dry.
///
/// Slow and bursty voices (#14933). Without word from the extension, where a reply begins and ends is guessed from the
/// silences: `quiet` plays what is held, `stallWindow` tells a late piece from the next reply. A voice that makes its
/// audio slower than it plays, or a sentence at a time with pauses between, broke both: a pause over `quiet` played a
/// half-gathered lead that ran dry at once, and one over `stallWindow` split the reply in two, so the lead never grew. An
/// extension with the `reply` feature (#14932) says where each reply begins and ends (`replyBegan`, `replyEnded`): inside
/// one, every piece that finds the player dry is a stall of that reply however long the pause, only `replyQuiet` (an
/// upstream that stops without ending its reply) plays a lead early, and its end plays what is held at once, so a short
/// reply never waits out `quiet`. Without those frames everything is guessed from the silences as before.
///
/// A 2-second lead lasts about `2 / (1 - speed)` seconds of a voice that comes at `speed` of its pace (10 s at 0.8x, 5 s
/// at 0.6x), so a voice that still runs dry with it gathers `raisedLeads.last`, a step reached only by running dry inside
/// a marked reply: a reply that merely came slow raises the lead no further than the step before it. A stall in a marked
/// reply that could be measured before that pause raises the lead straight to the step that lets the voice play for
/// `playThrough` at its pace (the pause counted), instead of one step per stall; and a raised lead waits as long as that
/// pace needs to gather it (`waitNow`, up to `longestWait`), where a fixed `1.5 x lead` played it half-gathered under
/// 0.67x. The lead in use (`level`) never grows for a voice that keeps up: a fast voice plays after 200 ms as before.
nonisolated struct VoicePlayout<Piece> {
    /// How much to gather before playing, until the voice stalls.
    static var lead: TimeInterval { 0.2 }
    /// The longest the first held piece waits for the rest of `lead`; a raised lead waits as much longer, or as long as the
    /// voice's pace needs (`waitNow`).
    static var wait: TimeInterval { 0.3 }
    /// The leads after the first stall, the second, the third and the fourth or more. The last is reached only by
    /// running dry inside a reply the extension marked (#14933).
    static var raisedLeads: [TimeInterval] { [0.6, 1.2, 2.0, 3.5] }
    /// The highest level without the extension's word, and for a reply that merely came slow: 2 s, as before #14933.
    /// Without `reply` frames the tail of every reply waits `quiet` for its lead, and a pause over `quiet` plays the lead
    /// half-gathered anyway, so a deeper one only adds silence there.
    static var guessedTop: Int { raisedLeads.count - 1 }
    /// A piece that comes this soon after the player ran dry is the same reply arriving late, not the next one (when the
    /// extension does not say).
    static var stallWindow: TimeInterval { 1.5 }
    /// While a raised lead gathers, what is held plays once nothing more has come for this long.
    static var quiet: TimeInterval { 1.0 }
    /// `quiet` inside a reply the extension said began (#14933): a pause between sentences is not its end, which the
    /// extension says; this only keeps an upstream that stops mid-reply from holding the voice back for good.
    static var replyQuiet: TimeInterval { 4.0 }
    /// A stall raises the lead at least far enough for the voice to play this long before it would run dry again, at the
    /// pace its reply came (#14933).
    static var playThrough: TimeInterval { 8.0 }
    /// The longest a raised lead waits for a slow voice to gather it (#14933).
    static var longestWait: TimeInterval { 8.0 }
    /// Replies in a row that would have played as well on the step below the lead in use before it comes down (#33179).
    static var calmToLower: Int { 3 }
    /// Less than this left in the player as a piece comes counts as run dry: the render position it is read from is up to
    /// a render cycle old, and the piece still has to be scheduled.
    static var floor: TimeInterval { 0.05 }

    /// The voice's rate in frames per second.
    let rate: Int
    /// The lead in use: 0 until the voice stalls, then the step of `raisedLeads` reached, at most their number.
    private(set) var level: Int
    /// How often the voice stalled in all, and how long the player had been dry when the last stall's piece came (0 when
    /// it still had less than `floor` left): for the call's log.
    private(set) var stalls = 0
    private(set) var lastGap: TimeInterval = 0
    private(set) var held: [Piece] = []
    private var heldFrames = 0
    private var firstHeldAt: TimeInterval = 0
    private var lastHeldAt: TimeInterval = 0
    /// Replies in a row since the lead last moved that could have done with the step below it (`calmToLower`).
    private(set) var calm = 0
    /// The reply arriving now (nil: none since the start or the last `clear`).
    private(set) var reply: VoiceReply?
    /// The reply that ended last, until `takeEnded` hands it on.
    private var ended: VoiceReply?
    /// The extension said a reply began and has not said it ended (#14933); false for one that does not say.
    private(set) var inReply = false
    /// The pace the last measured reply came at: what a raised lead waits for until the reply arriving can be measured.
    private(set) var lastSpeed: Double?
    /// What the replies said of the voice's pace so far (`VoiceLead.slow`).
    private var cameSlow: Bool?

    /// A new buffer at `rate`, at `level`: a call of a voice remembered slow starts higher (`VoiceLeadMemory`).
    init(rate: Int, level: Int = 0) {
        self.rate = rate
        self.level = min(max(level, 0), Self.raisedLeads.count)
    }

    /// A new buffer at `rate` for another player of the same call (a route change, new rates): the link and the voice
    /// are the ones it learned on, so the raised lead and the measured pace stay (#12922). Nothing is held, and no reply
    /// is open: the rest of one that was is guessed from the silences.
    func moved(to rate: Int) -> VoicePlayout {
        var next = VoicePlayout(rate: rate, level: level)
        next.lastSpeed = lastSpeed
        next.cameSlow = cameSlow
        next.calm = calm
        return next
    }

    /// How far the lead grew and what the replies said of the voice's pace, the one arriving included, for the next call
    /// of the same voice.
    var lead: VoiceLead { VoiceLead(level: level, slow: reply.map { Self.judged(cameSlow, $0) } ?? cameSlow) }

    /// What the replies so far (`slow`) and `reply` say of the voice's pace: slow once one came slow or ran dry, kept up
    /// once one was measured and none came slow, unknown until then.
    private static func judged(_ slow: Bool?, _ reply: VoiceReply) -> Bool? {
        if reply.stalls > 0 || reply.isSlow { return true }
        return reply.speed != nil && slow == nil ? false : slow
    }

    /// How much to gather before playing now.
    var leadNow: TimeInterval { Self.stepLead(level) }

    /// The lead at `level`: `lead` at 0, else that step of `raisedLeads`.
    static func stepLead(_ level: Int) -> TimeInterval { level == 0 ? Self.lead : raisedLeads[level - 1] }

    /// Seconds of the voice held, waiting for the lead or for `due` (`playout` reports, #33179).
    var heldSeconds: TimeInterval { Double(heldFrames) / Double(rate) }

    /// `leadNow` in frames at the voice's rate.
    var leadFrames: Int { max(1, Int(Double(rate) * leadNow)) }

    /// The longest the first held piece waits for the rest of `leadNow`: `wait`, and for a raised lead as much longer, or
    /// as long as gathering it takes at the pace the reply comes (the last one's until it can be measured), up to
    /// `longestWait`.
    var waitNow: TimeInterval {
        guard level > 0 else { return Self.wait }
        let scaled = Self.wait * leadNow / Self.lead
        guard let speed = reply?.speed ?? lastSpeed, speed > 0 else { return scaled }
        return max(scaled, min(Self.longestWait, leadNow / speed + Self.wait))
    }

    /// Something is held, waiting for the lead or for `due`.
    var isHolding: Bool { !held.isEmpty }

    /// When what is held is to play, lead or not (nil: nothing is held): once the first has waited `waitNow`, and while a
    /// raised lead gathers, once nothing more has come for `quiet` (`replyQuiet` inside a reply the extension marked).
    var due: TimeInterval? {
        guard !held.isEmpty else { return nil }
        let waited = firstHeldAt + waitNow
        guard level > 0 else { return waited }
        return min(waited, lastHeldAt + (inReply ? Self.replyQuiet : Self.quiet))
    }

    /// The lowest level whose lead lets a voice that comes at `speed` of its pace play for `playThrough` before it runs
    /// dry (0 for an unmeasured or a fast one), at most the last.
    static func fitting(_ speed: Double?) -> Int {
        guard let speed, speed < 1 else { return 0 }
        let needed = playThrough * (1 - max(0, speed))
        return (raisedLeads.firstIndex { $0 >= needed } ?? raisedLeads.count - 1) + 1
    }

    /// A piece of the voice, `frames` long, arrived at `now`. `left` is what the player still had to play then, in seconds,
    /// read off its render position (`VoicePlayerClock`): negative once it had played everything out, as long ago as that;
    /// nil when it has played nothing since it started or was cleared. What to schedule now, in order (empty while it is
    /// held).
    mutating func add(_ piece: Piece, frames: Int, left: TimeInterval?, at now: TimeInterval) -> [Piece] {
        let seconds = Double(frames) / Double(rate)
        if held.isEmpty, let left, left >= Self.floor {
            arrived(seconds, at: now, left: left)
            return [piece]
        }
        if held.isEmpty {
            // The same reply, late: the player ran dry in the middle of it, or is about to. Inside a reply the extension
            // marked, however long it paused.
            if reply != nil, let left, inReply || -left < Self.stallWindow {
                // Its pace, this pause included, once it could be measured without it: one hiccup early in a fast
                // voice's reply is no slow voice.
                let measured = reply?.speed != nil
                stalls += 1
                calm = 0
                lastGap = max(0, -left)
                reply?.stalls += 1
                arrived(seconds, at: now, left: left)
                let top = inReply ? Self.raisedLeads.count : Self.guessedTop
                let next = max(level + 1, inReply && measured ? Self.fitting(reply?.speed) : 0)
                level = max(level, min(next, top))
            } else {
                endReply()
                arrived(seconds, at: now, left: nil)
            }
            firstHeldAt = now
        } else {
            arrived(seconds, at: now, left: nil)
        }
        held.append(piece)
        heldFrames += frames
        lastHeldAt = now
        return heldFrames >= leadFrames ? release() : []
    }

    /// A pause `pause` long inside a timed voice's reply (#29298: the avatar's Opus sends nothing for silence) before the
    /// piece after it, as that piece comes with `left` to play (`VoicePlayerClock.left`): the silence to schedule first.
    /// While the lead gathers, all of it, held with the rest (`held`: add it as a piece); otherwise only what of it is
    /// still ahead of the player (`VoicePlayerClock.pauseAhead`), counted with the reply's audio, so a voice that pauses,
    /// however long, is neither taken for one that comes slow nor a stall.
    mutating func pause(_ pause: TimeInterval, left: TimeInterval?, at now: TimeInterval) -> (silence: TimeInterval, held: Bool) {
        guard pause > 0 else { return (0, false) }
        if isHolding { return (pause, true) }
        arrived(pause, at: now, left: nil)
        return (VoicePlayerClock.pauseAhead(pause, left: left), false)
    }

    /// What is held, to play now (`due` came); nothing is held afterwards.
    mutating func release() -> [Piece] {
        defer {
            held = []
            heldFrames = 0
        }
        return held
    }

    /// Drops what is held (`clear`, a new player): the reply arriving is cut off, and the next piece is not taken for one
    /// that came late. The extension sends its `clear` before the end of the reply it cuts off.
    mutating func clear() {
        held = []
        heldFrames = 0
        inReply = false
        endReply(cut: true)
    }

    /// The extension says a reply begins (#14933): its pieces are one reply until it says it ended.
    mutating func replyBegan() {
        endReply()
        inReply = true
    }

    /// The extension says the reply is over (#14933): what is held is to play now, as nothing more of it comes.
    mutating func replyEnded() -> [Piece] {
        inReply = false
        endReply()
        return release()
    }

    /// The reply arriving is over (the next began, it was cut off, the call ends), kept for `takeEnded`. One that came
    /// slower than it plays (`VoiceReply.isSlow`) without running dry raises the lead for the next, as a stall would:
    /// at that speed the next one runs dry once its lead is used up. Only up to the step before the last: the last is
    /// for a voice that runs dry even so.
    mutating func endReply(cut: Bool = false) {
        guard var reply else { return }
        self.reply = nil
        reply.cut = cut
        if let speed = reply.speed { lastSpeed = speed }
        cameSlow = Self.judged(cameSlow, reply)
        if reply.stalls == 0, reply.isSlow, level < Self.guessedTop {
            level += 1
            calm = 0
            reply.raisedLead = true
        } else if !cut {
            lowerIfCalm(&reply)
        }
        ended = reply
    }

    /// A reply that was over, not cut off (#33179): one that neither ran dry nor came slow, and whose player never had
    /// less left than the part of the lead above the step below (so that step would have kept it playing too), counts
    /// towards bringing the lead down; `calmToLower` of them in a row bring it down a step. Any other resets the count.
    private mutating func lowerIfCalm(_ reply: inout VoiceReply) {
        guard level > 0, reply.stalls == 0, !reply.isSlow, (reply.lowest ?? .infinity) >= leadNow - Self.stepLead(level - 1)
        else {
            calm = 0
            return
        }
        calm += 1
        guard calm >= Self.calmToLower else { return }
        level -= 1
        calm = 0
        reply.loweredLead = true
    }

    /// The reply that ended since the last call, once (for the call's log).
    mutating func takeEnded() -> VoiceReply? {
        defer { ended = nil }
        return ended
    }

    private mutating func arrived(_ seconds: TimeInterval, at now: TimeInterval, left: TimeInterval?) {
        if reply == nil {
            reply = VoiceReply(began: now, seconds: seconds, marked: inReply)
        } else {
            reply?.add(seconds, at: now, left: left)
        }
    }
}

/// How far a call's jitter buffer grew (`VoicePlayout.level`) and what its replies said of the voice's pace (#14933): the
/// next call of the same voice starts from it (`VoiceLeadMemory`).
nonisolated struct VoiceLead: Equatable, Sendable {
    var level = 0
    /// True once a reply came slower than it plays or the player ran dry mid-reply; false when the replies measured all
    /// kept up; nil when none could be measured.
    var slow: Bool?
}

/// One reply as its pieces arrived (#13963): how fast it came against how fast it plays, and how little the player had
/// left as they came. The call's log has a line for each; `VoicePlayout` raises the lead after a slow one.
nonisolated struct VoiceReply: Equatable, Sendable {
    /// Below this speed, measured over at least `measureSpan`, a reply came slower than it plays. Not 1: an upstream that
    /// sends at the voice's own pace measures a few percent either side of it, and its lead should not grow reply by reply.
    static let slow = 0.95
    /// A reply that came within this is too quick to measure: its speed would be its first pieces' burst.
    static let measureSpan: TimeInterval = 1.5

    /// When its first and its last piece came.
    var began: TimeInterval
    var last: TimeInterval
    /// The voice it brought, in seconds, and its last piece's length.
    var seconds: TimeInterval
    var lastPiece: TimeInterval
    /// The least the player had left as one of its pieces came while nothing was held (nil: none did); 0 when it had run
    /// dry.
    var lowest: TimeInterval?
    /// How often the player ran dry in it.
    var stalls = 0
    /// It was cut off (`clear`, a new player) rather than over.
    var cut = false
    /// It came so slowly that the lead was raised for the next one.
    var raisedLead = false
    /// It was the last of `VoicePlayout.calmToLower` calm replies, and the lead came down a step for the next (#33179).
    var loweredLead = false
    /// The extension said where it began and ended (`reply` frames, #14933) rather than its silences telling.
    var marked = false

    init(began: TimeInterval, seconds: TimeInterval, marked: Bool = false) {
        self.began = began
        last = began
        self.seconds = seconds
        lastPiece = seconds
        self.marked = marked
    }

    /// How long its pieces took to come, first to last.
    var span: TimeInterval { last - began }

    /// How fast it came against how fast it plays (1: as fast; 4: four times faster), up to its last piece; nil when it
    /// came within `measureSpan`.
    var speed: Double? { span >= Self.measureSpan ? (seconds - lastPiece) / span : nil }

    /// It came slower than it plays (`slow`).
    var isSlow: Bool { speed.map { $0 < Self.slow } ?? false }

    /// One more piece, `piece` seconds long, at `now`, with `left` in the player (nil: not measured, as while held).
    mutating func add(_ piece: TimeInterval, at now: TimeInterval, left: TimeInterval?) {
        last = now
        seconds += piece
        lastPiece = piece
        if let left { lowest = min(lowest ?? .infinity, max(0, left)) }
    }

    /// Its line in the call's log, with the lead the next reply gathers: numbers only, nothing that was said.
    func logLine(lead: TimeInterval) -> String {
        func ms(_ t: TimeInterval) -> String { "\(Int((t * 1000).rounded())) ms" }
        let pace = speed.map { String(format: "%.2fx its pace", $0) } ?? "too quickly to measure"
        return "a reply of \(ms(seconds)) came in \(ms(span)) (\(pace)); the player's lowest cushion \(lowest.map(ms) ?? "not measured"), "
            + "ran dry \(stalls) times, \(cut ? "cut off" : "over")\(marked ? " (marked by the extension)" : ""); the next gathers \(ms(lead))"
            + (raisedLead ? ", raised as it came slower than it plays" : "")
            + (loweredLead ? ", lowered as the last replies kept up" : "")
    }
}

/// Where what was scheduled on a player ends on the player's own timeline (#13963), so what it still has to play is read
/// off its render position as it renders, not an output latency later from its completions. The player's timeline starts
/// at zero when it starts playing and goes on through silence; a buffer scheduled while it has nothing left plays as soon
/// as it can. Every buffer counts, the app's own cues too: the voice plays behind them.
///
/// The avatar's voice (#29298) comes with presentation times: where each such buffer starts on the player's timeline is
/// kept beside its time (`marks`), so the moment being heard reads back as a time on the avatar's timeline
/// (`playhead`), the clock its pictures are shown by.
nonisolated struct VoicePlayerClock: Equatable, Sendable {
    /// The end of what was scheduled, in seconds on the player's timeline (nil: nothing since it started).
    private(set) var end: TimeInterval?
    /// The timed buffers still to play or playing, in order: where each starts on the player's timeline, how long it is
    /// and its presentation time.
    private(set) var marks: [Mark] = []

    nonisolated struct Mark: Equatable, Sendable {
        var start: TimeInterval
        var seconds: TimeInterval
        var stamp: VoiceMediaStamp
    }

    /// How long a mark is kept after it played out: the output latency is subtracted from the render position, which
    /// may reach back that far.
    static let keepPlayed: TimeInterval = 1

    /// What is left to play with the player rendered up to `rendered` (seconds on its timeline; nil: not yet): negative
    /// once it played everything out, as long ago as that; nil when nothing was scheduled since it started.
    func left(rendered: TimeInterval?) -> TimeInterval? {
        guard let end else { return nil }
        return end - (rendered ?? 0)
    }

    /// A buffer `seconds` long went onto the player, rendered up to `rendered`: it plays after what is left. `stamp`:
    /// where it starts on the avatar's timeline.
    mutating func scheduled(_ seconds: TimeInterval, rendered: TimeInterval?, stamp: VoiceMediaStamp? = nil) {
        let start = max(end ?? 0, rendered ?? 0)
        end = start + seconds
        if let rendered { marks.removeAll { $0.start + $0.seconds < rendered - Self.keepPlayed } }
        if let stamp { marks.append(Mark(start: start, seconds: seconds, stamp: stamp)) }
    }

    /// The moment heard at `heard` seconds on the player's timeline (its render position less the output latency), as a
    /// time on the avatar's timeline: inside a timed buffer, or nil (before the first, between replies, after the last).
    func playhead(heard: TimeInterval) -> VoiceMediaStamp? {
        guard let mark = marks.last(where: { $0.start <= heard }), heard < mark.start + mark.seconds else { return nil }
        return mark.stamp.advanced(by: heard - mark.start)
    }

    /// What of a pause `pause` long in a timed voice (#29298: the avatar's Opus sends nothing for silence) is still
    /// ahead of the player as the piece after it comes with `left` to play (`left(rendered:)`: negative once it played
    /// everything out, as long ago as that). The part it already spent silent passed in real time; scheduled again it
    /// would make the piece, and every one after it in the reply, that much late. Nothing before anything played.
    static func pauseAhead(_ pause: TimeInterval, left: TimeInterval?) -> TimeInterval {
        guard pause > 0, let left else { return 0 }
        return max(0, pause + min(0, left))
    }

    /// The player stopped (`clear`, a new player): its timeline starts again at zero.
    mutating func restart() {
        end = nil
        marks = []
    }
}

/// What the speaker has actually played of the reply arriving now (feature `playout`, #33179): the audio received since
/// its `reply{start, id}` less what is still held, queued or on its way to the speaker (`VoiceAudio.pending`), which the
/// extension times the model's speech by instead of guessing from the audio's length. What is still to play of the
/// reply before it plays first, so it counts as none of this one's. A report goes only when the position moved since the
/// last (or when forced: before an interrupt or a clear), never for a reply without an id, nor after a `reset`.
nonisolated struct VoicePlayoutReport: Equatable, Sendable {
    /// What to send: the reply's id and what of it was played, in milliseconds.
    nonisolated struct Report: Equatable, Sendable {
        var replyID: Int
        var playedMs: Int
    }

    private var replyID: Int?
    private var received: TimeInterval = 0
    private var lastMs: Int?

    /// A reply is being tracked.
    var active: Bool { replyID != nil }

    /// A `reply{start}` with `id` (nil: an extension without `playout`, or a call with the avatar: nothing is reported).
    mutating func begin(_ id: Int?) {
        self = VoicePlayoutReport()
        replyID = id
    }

    /// `seconds` of the reply's voice went to the player.
    mutating func add(_ seconds: TimeInterval) {
        if replyID != nil, seconds > 0 { received += seconds }
    }

    /// The report to send now, with `pending` still to be heard; nil without a reply or when nothing moved.
    mutating func report(pending: TimeInterval, force: Bool = false) -> Report? {
        guard let replyID else { return nil }
        let played = max(0, Int(((received - max(0, pending)) * 1000).rounded()))
        guard force || played != lastMs else { return nil }
        lastMs = played
        return Report(replyID: replyID, playedMs: played)
    }

    /// The reply was cut off, or the connection went: nothing more of it is reported.
    mutating func reset() {
        self = VoicePlayoutReport()
    }
}
