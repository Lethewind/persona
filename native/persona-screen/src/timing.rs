//! What the helper puts in timing: per frame, how long capture and encoding took and when it went out; per receiver
//! report, how long that frame took to come back as one. For the client's tier choice it also counts the frames
//! skipped, the time frames waited to be written, and the most frames the encoder held at once.
//!
//! Ported from apple/Packages/PersonaScreenCore/Timing.swift. Pure: the source keeps one on its queue and takes it on
//! its once-a-second tick.

use std::collections::{HashMap, VecDeque};

use crate::wire::Timing;

/// Frames remembered for matching reports to (a report names one frame; older ones are forgotten).
pub const REMEMBERED: usize = 256;

#[derive(Debug, Clone, Default)]
pub struct TimingWindow {
    sent_at: HashMap<u32, u64>,
    order: VecDeque<u32>,
    capture: Vec<f64>,
    encode: Vec<f64>,
    network: Vec<f64>,
    frames: i64,
    bytes: i64,
    since: Option<u64>,
    skipped: i64,
    blocked_micros: i64,
    pending: i64,
}

impl TimingWindow {
    pub fn new() -> Self {
        Self::default()
    }

    /// Frame "number" went out at "now", "bytes" long, after capture and encoding took these. blocked_micros is how
    /// long writing it to the stream took. A refinement pass counts only its bytes.
    #[allow(clippy::too_many_arguments)]
    pub fn sent(
        &mut self,
        number: u32,
        now: u64,
        capture_micros: i64,
        encode_micros: i64,
        bytes: i64,
        blocked_micros: i64,
        refinement: bool,
    ) {
        if self.since.is_none() {
            self.since = Some(now);
        }
        if refinement {
            self.bytes = self.bytes.saturating_add(bytes.max(0));
            return;
        }
        self.blocked_micros = self.blocked_micros.saturating_add(blocked_micros.max(0));
        if self.sent_at.insert(number, now).is_none() {
            self.order.push_back(number);
        }
        while self.order.len() > REMEMBERED {
            if let Some(old) = self.order.pop_front() {
                self.sent_at.remove(&old);
            }
        }
        self.capture.push(ms(capture_micros));
        self.encode.push(ms(encode_micros));
        self.frames += 1;
        self.bytes = self.bytes.saturating_add(bytes.max(0));
    }

    /// The client's report on frame "frame" came at "now": half the round trip is the network's share. Counted once.
    pub fn reported(&mut self, frame: u32, now: u64) {
        if let Some(at) = self.sent_at.remove(&frame) {
            if now >= at {
                self.network.push((now - at) as f64 / 2000.0);
            }
        }
    }

    /// A captured frame was left out: the queue was over half a second.
    pub fn skipped_frame(&mut self) {
        self.skipped += 1;
    }

    /// The encoder holds "count" frames now; the most of the second goes out as pending.
    pub fn encoder_holds(&mut self, count: i64) {
        self.pending = self.pending.max(count);
    }

    /// The medians since the last take, and what went out over that time; none when no frame went out (a still
    /// screen, or paused). Starts the next window either way.
    pub fn take(&mut self, now: u64, target_kbps: Option<i64>) -> Option<Timing> {
        let result = self.compute(now, target_kbps);
        self.capture.clear();
        self.encode.clear();
        self.network.clear();
        self.frames = 0;
        self.bytes = 0;
        self.skipped = 0;
        self.blocked_micros = 0;
        self.pending = 0;
        self.since = Some(now);
        result
    }

    fn compute(&self, now: u64, target_kbps: Option<i64>) -> Option<Timing> {
        let since = self.since?;
        if self.frames <= 0 || now <= since {
            return None;
        }
        let seconds = (now - since) as f64 / 1_000_000.0;
        let mut t = Timing {
            capture_ms: median(&self.capture),
            encode_ms: median(&self.encode),
            network_ms: median(&self.network),
            kbps: clamped_int((self.bytes as f64 * 8.0 / 1000.0 / seconds).round()),
            fps: clamped_int((self.frames as f64 / seconds).round()),
            target_kbps: None,
            skipped: None,
            blocked_ms: None,
            pending: None,
        };
        if let Some(target) = target_kbps {
            t.target_kbps = Some(target);
            t.skipped = Some(self.skipped);
            t.blocked_ms = Some(ms(self.blocked_micros));
            t.pending = Some(self.pending);
        }
        Some(t)
    }
}

fn clamped_int(value: f64) -> i64 {
    if value.is_nan() || value <= 0.0 {
        0
    } else {
        value as i64 // saturates at i64::MAX
    }
}

/// Milliseconds to a tenth, never below 0 (a capture backend may hand frames over before their display time).
fn ms(micros: i64) -> f64 {
    (micros.max(0) as f64 / 100.0).round() / 10.0
}

pub fn median(values: &[f64]) -> Option<f64> {
    if values.is_empty() {
        return None;
    }
    let mut sorted = values.to_vec();
    sorted.sort_by(|a, b| a.partial_cmp(b).unwrap_or(std::cmp::Ordering::Equal));
    let mid = sorted.len() / 2;
    let m = if sorted.len() % 2 == 1 {
        sorted[mid]
    } else {
        (sorted[mid - 1] + sorted[mid]) / 2.0
    };
    Some((m * 10.0).round() / 10.0)
}
