//! Idle refinement (frame flag 2): when the screen stops changing, the last picture is encoded again at a higher
//! bitrate a few times, so text sharpens even at a low tier.
//!
//! A pass goes only while the link is calm (rate::RateController::calm), so refinement never builds a queue, and a
//! pass that came back queued ends the passes until the next change. Its frames' reports are kept out of the rate
//! controller's numbers: a large frame sent on purpose must not read as congestion, nor count as the link's delivered
//! rate.
//!
//! Ported from apple/Packages/PersonaScreenCore/Refinement.swift.

use crate::plan;

/// Quiet time after the last change before the first pass, and between passes.
pub const FIRST_AFTER_MICROS: u64 = 300_000;
pub const BETWEEN_MICROS: u64 = 200_000;
/// Passes per still moment. Each refines the one before (the encoder codes what is still off from the source).
pub const PASSES: i64 = 3;
/// Tries per still moment, dropped ones included: a rate-controlled encoder drops whole frames while the stream is
/// over budget, so a dropped pass is tried again 200 ms later.
pub const ATTEMPTS: i64 = 12;
/// A pass's bitrate as a multiple of the stream's current target: one frame gets about this many frames' budget.
pub const BOOST: i64 = 4;

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Refinement {
    changed_at: Option<u64>,
    last_pass_at: Option<u64>,
    done: i64,
    tries: i64,
}

impl Refinement {
    pub fn new() -> Self {
        Self::default()
    }

    /// Passes done so far in this still moment.
    pub fn done(&self) -> i64 {
        self.done
    }

    /// The screen changed (a frame went out) at "now", or the size did: refinement starts over.
    pub fn changed(&mut self, now: u64) {
        self.changed_at = Some(now);
        self.last_pass_at = None;
        self.done = 0;
        self.tries = 0;
    }

    /// Nothing to refine (capture stopped, or paused): no pass until the next change.
    pub fn reset(&mut self) {
        self.changed_at = None;
        self.last_pass_at = None;
        self.done = 0;
        self.tries = 0;
    }

    /// A pass's frame came back queued past the rate controller's cut threshold: no more passes until the next change.
    pub fn queued(&mut self) {
        self.done = PASSES;
    }

    /// Whether a pass is due at "now", the link being calm.
    pub fn due(&self, now: u64, calm: bool) -> bool {
        if !calm || self.done >= PASSES || self.tries >= ATTEMPTS {
            return false;
        }
        let Some(changed_at) = self.changed_at else {
            return false;
        };
        match self.last_pass_at {
            Some(last) => now >= last && now - last >= BETWEEN_MICROS,
            None => now >= changed_at && now - changed_at >= FIRST_AFTER_MICROS,
        }
    }

    /// A pass went to the encoder at "now".
    pub fn passed(&mut self, now: u64) {
        self.last_pass_at = Some(now);
        self.done += 1;
        self.tries += 1;
    }

    /// The encoder dropped that pass: it doesn't count, and is tried again after BETWEEN_MICROS.
    pub fn dropped(&mut self) {
        self.done = (self.done - 1).max(0);
    }

    /// The bitrate a pass is encoded at, in kbit/s: BOOST times the target, within the helper's range.
    pub fn kbps(target: i64) -> i64 {
        let clamped = target.clamp(0, plan::MAX_KBPS);
        (clamped * BOOST).clamp(plan::MIN_KBPS, plan::MAX_KBPS)
    }
}
