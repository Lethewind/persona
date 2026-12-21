//! Bandwidth adaptation from receiver reports: each report becomes a queueing delay (its one-way delay above the lowest
//! seen over the last 10 s, so the clocks' offset cancels), and the target bitrate is cut 30% over 150 ms, frames are
//! skipped over 500 ms, and it is raised 10% after 2 s under 50 ms, never past the client's cap. A client that picks
//! quality tiers sets a bitrate band: the bitrate then moves only inside it, a cut goes to 85% of the rate the reports
//! say arrived over the last second, and the first 10 s raise 25% after each calm second until the first cut.
//!
//! Ported from apple/Packages/PersonaScreenCore/RateController.swift. Times are microseconds on the helper's monotonic
//! clock, passed in: the struct holds no clock of its own, so a test drives it with any timeline.

use crate::plan;
use crate::wire::Report;

/// What one report changed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Decision {
    /// The new target bitrate in kbit/s, or none when it stays.
    pub kbps: Option<i64>,
    /// Frames are being skipped until the queue drains (admit() says which ones still go).
    pub skipping: bool,
    /// The client could not decode a frame: the next one should be a keyframe.
    pub keyframe: bool,
}

pub const CUT_ABOVE_MICROS: i64 = 150_000;
pub const SKIP_ABOVE_MICROS: i64 = 500_000;
pub const RAISE_BELOW_MICROS: i64 = 50_000;
/// How long the queue must stay under RAISE_BELOW_MICROS before each raise.
pub const CALM_MICROS: u64 = 2_000_000;
/// After a cut, the next waits this long: one congested moment cuts once, not once for every report it delays.
pub const CUT_HOLD_MICROS: u64 = 500_000;
/// While skipping, one frame still goes this often, so reports keep coming and say when the queue has drained.
pub const PROBE_MICROS: u64 = 250_000;
/// The window the one-way delay's floor is taken over.
pub const BASELINE_MICROS: u64 = 10_000_000;

/// With a band: how long slow start lasts from the first report, and how calm a second must be before each raise.
pub const SLOW_START_MICROS: u64 = 10_000_000;
pub const SLOW_START_CALM_MICROS: u64 = 1_000_000;
/// With a band: the arrivals the delivered rate is measured over (by the client's clock), and what makes it a
/// measurement rather than a guess: at least this many reports spread over at least this long.
pub const DELIVERED_WINDOW_MICROS: u64 = 1_000_000;
pub const DELIVERED_MIN_REPORTS: usize = 4;
pub const DELIVERED_MIN_SPAN_MICROS: u64 = 200_000;

#[derive(Debug, Clone)]
pub struct RateController {
    kbps: i64,
    cap: i64,
    floor_kbps: i64,
    tiered: bool,
    skipping: bool,
    last_queue_micros: Option<i64>,
    /// The window's one-way delays, increasing, each with when it came: the first is the window's lowest.
    baseline: Vec<(u64, i64)>,
    last_cut: Option<u64>,
    calm_since: Option<u64>,
    last_probe: Option<u64>,
    first_report: Option<u64>,
    ever_cut: bool,
    /// The last second's reports by arrival (the client's clock) and the bytes each says came since the one before.
    arrivals: Vec<(u64, u32)>,
}

impl RateController {
    /// cap: the client's max_kbps; the stream starts at plan::initial_kbps(cap).
    pub fn new(cap: i64) -> Self {
        Self {
            kbps: plan::initial_kbps(cap),
            cap: plan::cap_kbps(cap),
            floor_kbps: plan::MIN_KBPS,
            tiered: false,
            skipping: false,
            last_queue_micros: None,
            baseline: Vec::new(),
            last_cut: None,
            calm_since: None,
            last_probe: None,
            first_report: None,
            ever_cut: false,
            arrivals: Vec::new(),
        }
    }

    /// The current target bitrate in kbit/s.
    pub fn kbps(&self) -> i64 {
        self.kbps
    }

    /// The client's cap in kbit/s: the band's ceiling.
    pub fn cap(&self) -> i64 {
        self.cap
    }

    /// The band's floor in kbit/s: the helper's own minimum until the client sets a band.
    pub fn floor_kbps(&self) -> i64 {
        self.floor_kbps
    }

    /// The client set a band: cuts follow the delivered rate and the first seconds raise faster.
    pub fn tiered(&self) -> bool {
        self.tiered
    }

    pub fn skipping(&self) -> bool {
        self.skipping
    }

    /// The last report's queueing delay in microseconds (refinement frames' excluded); none before the first.
    pub fn last_queue_micros(&self) -> Option<i64> {
        self.last_queue_micros
    }

    /// A new cap from the client (update.max_kbps). A cap below the current bitrate takes effect at once and is
    /// returned; a higher one is reached by raising as usual.
    pub fn set_cap(&mut self, requested: i64) -> Option<i64> {
        self.set_band(None, Some(requested), None)
    }

    /// The client's bitrate band from start or update: any of its floor (min_kbps, which turns the band on), its
    /// ceiling (max_kbps) and the bitrate to go to now (target_kbps). The bitrate is kept inside the band; the new one
    /// is returned when it changed.
    pub fn set_band(
        &mut self,
        min: Option<i64>,
        max: Option<i64>,
        target: Option<i64>,
    ) -> Option<i64> {
        if let Some(ceiling) = max {
            self.cap = plan::cap_kbps(ceiling);
        }
        if let Some(floor) = min {
            self.tiered = true;
            self.floor_kbps = plan::floor_kbps(floor, self.cap);
        } else {
            self.floor_kbps = self.floor_kbps.min(self.cap);
        }
        let next = target
            .unwrap_or(self.kbps)
            .max(self.floor_kbps)
            .min(self.cap);
        if next == self.kbps {
            return None;
        }
        self.kbps = next;
        if target.is_some() {
            self.calm_since = None; // a bitrate the client chose earns its own calm stretch before a raise
        }
        Some(self.kbps)
    }

    /// The stream moved to another network path (the client's update.path): the one-way delay changes with the path,
    /// so the 10 s floor starts over from the next report, and so do the delivered rate and the calm stretch. The
    /// bitrate stays; the client sets a tier for the new path.
    pub fn path_changed(&mut self) {
        self.baseline.clear();
        self.arrivals.clear();
        self.calm_since = None;
        self.last_queue_micros = None;
    }

    /// The queueing delay of a report with this one-way delay, after adding it to the window.
    fn queueing(&mut self, delay: i64, now: u64) -> i64 {
        while let Some(&(_, last)) = self.baseline.last() {
            if last >= delay {
                self.baseline.pop();
            } else {
                break;
            }
        }
        self.baseline.push((now, delay));
        while self.baseline.len() > 1
            && now > self.baseline[0].0
            && now - self.baseline[0].0 > BASELINE_MICROS
        {
            self.baseline.remove(0);
        }
        delay.checked_sub(self.baseline[0].1).unwrap_or(i64::MAX)
    }

    /// Adds a report's arrival to the delivered-rate window. An arrival before the last one (the client's clock moved)
    /// starts the window over.
    fn arrived(&mut self, report: &Report) {
        if let Some(&(last, _)) = self.arrivals.last() {
            if report.arrival_micros < last {
                self.arrivals.clear();
            }
        }
        self.arrivals
            .push((report.arrival_micros, report.bytes_since_last));
        let newest = report.arrival_micros;
        while self.arrivals.len() > 1
            && newest > self.arrivals[0].0
            && newest - self.arrivals[0].0 > DELIVERED_WINDOW_MICROS
        {
            self.arrivals.remove(0);
        }
    }

    /// The rate that arrived over the last second, in kbit/s: the bytes reported after the window's first arrival,
    /// over the time from it to the last. None when too few reports or too short a time say it.
    pub fn delivered_kbps(&self) -> Option<i64> {
        if self.arrivals.len() < DELIVERED_MIN_REPORTS {
            return None;
        }
        let first = self.arrivals.first()?.0;
        let last = self.arrivals.last()?.0;
        if last <= first {
            return None;
        }
        let span = last - first;
        if span < DELIVERED_MIN_SPAN_MICROS {
            return None;
        }
        let mut bytes: u64 = 0;
        for &(_, b) in &self.arrivals[1..] {
            bytes = bytes.saturating_add(b as u64);
        }
        let total = (bytes as u128 * 8000) / (span as u128);
        if total > i64::MAX as u128 {
            Some(i64::MAX)
        } else {
            Some(total as i64)
        }
    }

    /// The link has no queue to speak of: not skipping, and the last report's queueing under the cut threshold. Idle
    /// refinement sends only then.
    pub fn calm(&self) -> bool {
        !self.skipping && self.last_queue_micros.unwrap_or(0) <= CUT_ABOVE_MICROS
    }

    /// The queueing delay a report shows against the window's floor, without adding it to anything: for a refinement
    /// frame's report, which says whether that pass queued but must not move the floor or the rate.
    pub fn queueing_of(&self, report: &Report) -> Option<i64> {
        let floor = self.baseline.first()?.1;
        let delay = (report.arrival_micros as i64).wrapping_sub(report.capture_micros as i64);
        match delay.checked_sub(floor) {
            Some(diff) => Some(diff),
            None => Some(if delay >= floor { i64::MAX } else { i64::MIN }),
        }
    }

    /// One receiver report, received at "now". A refinement frame's report asks for a keyframe if the client could not
    /// decode it and changes nothing else: a large frame sent on purpose, while the screen is still, says nothing about
    /// the link's rate and must not read as congestion.
    pub fn receive(&mut self, report: &Report, now: u64, refinement: bool) -> Decision {
        if refinement {
            return Decision {
                kbps: None,
                skipping: self.skipping,
                keyframe: report.decoding_error(),
            };
        }
        let delay = (report.arrival_micros as i64).wrapping_sub(report.capture_micros as i64);
        let queue = self.queueing(delay, now);
        self.last_queue_micros = Some(queue);
        self.arrived(report);
        if self.first_report.is_none() {
            self.first_report = Some(now);
        }
        let mut decision = Decision {
            kbps: None,
            skipping: false,
            keyframe: report.decoding_error(),
        };

        if queue > SKIP_ABOVE_MICROS {
            self.skipping = true;
        } else if self.skipping && queue <= CUT_ABOVE_MICROS {
            self.skipping = false;
            self.last_probe = None;
        }

        if queue > CUT_ABOVE_MICROS {
            self.calm_since = None;
            let may_cut = match self.last_cut {
                Some(last) => now >= last && now - last >= CUT_HOLD_MICROS,
                None => true,
            };
            if may_cut {
                self.last_cut = Some(now);
                self.ever_cut = true;
                let cut = self.floor_kbps.max(self.cut_target());
                if cut != self.kbps {
                    self.kbps = cut;
                    decision.kbps = Some(cut);
                }
            }
        } else if queue < RAISE_BELOW_MICROS {
            let since = self.calm_since.unwrap_or(now);
            self.calm_since = Some(since);
            let slow_start = self.tiered
                && !self.ever_cut
                && self
                    .first_report
                    .map(|f| now < f || now - f < SLOW_START_MICROS)
                    .unwrap_or(true);
            let need = if slow_start {
                SLOW_START_CALM_MICROS
            } else {
                CALM_MICROS
            };
            if now >= since && now - since >= need {
                self.calm_since = Some(now); // the next raise needs another calm stretch
                let raised = self.cap.min(if slow_start {
                    (self.kbps * 5 + 3) / 4
                } else {
                    (self.kbps * 11 + 9) / 10
                });
                if raised != self.kbps {
                    self.kbps = raised;
                    decision.kbps = Some(raised);
                }
            }
        } else {
            self.calm_since = None;
        }
        decision.skipping = self.skipping;
        decision
    }

    /// Where a cut goes: 30% down; with a band and a delivered rate, 85% of that rate.
    fn cut_target(&self) -> i64 {
        if self.tiered {
            if let Some(delivered) = self.delivered_kbps() {
                return self.kbps.min(delivered) * 85 / 100;
            }
        }
        self.kbps * 7 / 10
    }

    /// Whether a frame captured at "now" should be encoded: always, but while skipping only one per PROBE_MICROS.
    pub fn admit(&mut self, now: u64) -> bool {
        if !self.skipping {
            return true;
        }
        if let Some(last) = self.last_probe {
            if now < last || now - last < PROBE_MICROS {
                return false;
            }
        }
        self.last_probe = Some(now);
        true
    }
}
