//! The decisions the source makes from a client's start and update: codec, size, frame rate, bitrate; when a
//! configuration change may go to the capture backend; and the once-a-second check for a still, locked or absent
//! session. Ported from apple/Packages/PersonaScreenCore (CapturePlan, CaptureConfigGate, CaptureTick).

/// What a helper can do beyond protocol version 1, said in hello.features.
pub fn features() -> Vec<String> {
    vec!["tiers".to_string()]
}

/// The lowest and highest bitrate the helper encodes at, in kbit/s. The client's max_kbps is clamped into this range,
/// and adaptation never goes below the floor.
pub const MIN_KBPS: i64 = 200;
pub const MAX_KBPS: i64 = 50_000;

/// The bitrate a stream starts at before any receiver report: the client's cap, but no more than 4 Mbit/s, so a fresh
/// stream does not flood a relay before adaptation has seen how the link behaves.
pub const START_KBPS: i64 = 4_000;

/// The scales (pixels per point) the helper takes; a request outside is clamped.
pub const SCALE_MIN: f64 = 0.25;
pub const SCALE_MAX: f64 = 4.0;

/// The client's first choice that "available" can encode. With no overlap (an empty or unknown list) it is H.264,
/// which every phone and browser decodes.
pub fn codec(offered: &[String], available: &[String]) -> String {
    offered
        .iter()
        .map(|c| c.to_lowercase())
        .find(|c| available.iter().any(|a| a == c))
        .unwrap_or_else(|| "h264".to_string())
}

/// The encoded size for a display width x height pixels: the long edge at most max_size (0 or less: no cap), the
/// aspect ratio kept, never larger than the display, both sides even (both codecs need it) and at least 2.
pub fn size(width: i64, height: i64, max_size: i64) -> (i64, i64) {
    if width <= 0 || height <= 0 {
        return (2, 2);
    }
    fn even(v: i64) -> i64 {
        (v & !1).max(2)
    }
    let long = width.max(height);
    let short = width.min(height);
    if max_size <= 0 || long <= max_size {
        return (even(width), even(height));
    }
    // 128-bit, so the short edge is rounded without overflow or float error for any i64 inputs.
    let scaled_short =
        ((short as u128 * max_size as u128 + (long as u128 / 2)) / long as u128) as i64;
    if width >= height {
        (even(max_size), even(scaled_short))
    } else {
        (even(scaled_short), even(max_size))
    }
}

/// The encoded size for a display "points" in points and "pixels" in pixels at "scale" pixels per point: never more
/// than its pixels, then capped by max_size like size(). No scale: the display's pixels.
pub fn size_for_scale(
    points: (i64, i64),
    pixels: (i64, i64),
    scale: Option<f64>,
    max_size: i64,
) -> (i64, i64) {
    let scale = match scale {
        Some(s) if s.is_finite() && points.0 > 0 && points.1 > 0 => s,
        _ => return size(pixels.0, pixels.1, max_size),
    };
    let s = scale.clamp(SCALE_MIN, SCALE_MAX);
    let width = clamped_int((points.0 as f64 * s).round()).min(pixels.0.max(1));
    let height = clamped_int((points.1 as f64 * s).round()).min(pixels.1.max(1));
    size(width, height, max_size)
}

fn clamped_int(value: f64) -> i64 {
    if value.is_nan() || value <= 0.0 {
        0
    } else {
        value as i64 // saturates at i64::MAX
    }
}

/// The frame rate to capture at: the client's, kept within 1..=60.
pub fn fps(requested: i64) -> i64 {
    requested.clamp(1, 60)
}

/// The client's bitrate cap, kept within MIN_KBPS..=MAX_KBPS. 0 or less means no cap from the client.
pub fn cap_kbps(requested: i64) -> i64 {
    if requested <= 0 {
        MAX_KBPS
    } else {
        requested.clamp(MIN_KBPS, MAX_KBPS)
    }
}

/// The bitrate a stream starts at under the client's cap.
pub fn initial_kbps(cap: i64) -> i64 {
    cap_kbps(cap).min(START_KBPS)
}

/// The bitrate band's floor the client asked for, kept within MIN_KBPS and the ceiling cap.
pub fn floor_kbps(requested: i64, cap: i64) -> i64 {
    requested.max(MIN_KBPS).min(cap_kbps(cap))
}

/// When the source may hand the capture backend a new configuration. A change made before capture has started can be
/// lost by a backend that keeps the configuration it was opened with; such a change waits and is applied once capture
/// runs. One waiting change carries them all, since the configuration applied is the latest.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ConfigGate {
    started: bool,
    pending: bool,
}

impl ConfigGate {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn started(&self) -> bool {
        self.started
    }

    pub fn pending(&self) -> bool {
        self.pending
    }

    /// The configuration changed: true to apply it now; false when it waits for capture to start.
    pub fn changed(&mut self) -> bool {
        if self.started {
            true
        } else {
            self.pending = true;
            false
        }
    }

    /// Capture started: true when a change waits and is to be applied now.
    pub fn capture_started(&mut self) -> bool {
        self.started = true;
        let pending = self.pending;
        self.pending = false;
        pending
    }

    /// A new capture (or none): it starts again from not started, nothing waiting.
    pub fn reset(&mut self) {
        *self = Self::default();
    }
}

/// What the once-a-second check decided.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Action {
    None,
    /// Stop capture and send paused with this reason.
    Pause(String),
    /// The session is back: send resumed and start capture again.
    Resume,
    /// Send a heartbeat: nothing went out for a second.
    Heartbeat,
}

/// How long without a frame before a heartbeat.
pub const HEARTBEAT_MICROS: u64 = 1_000_000;

/// Why a session stops capture, as sent in paused.
pub const LOCKED: &str = "locked";
pub const LOGIN_WINDOW: &str = "login_window";
pub const PERMISSION: &str = "permission";
pub const DISPLAY_GONE: &str = "display_gone";
pub const BUSY: &str = "busy";

/// session: why the session stops capture now, or none. paused: why capture is stopped, as sent in paused; none
/// while it runs. capturing: a capture stream is open. since_last_sent: microseconds since the last frame or
/// heartbeat went out.
pub fn decide(
    session: Option<&str>,
    paused: Option<&str>,
    capturing: bool,
    since_last_sent: u64,
) -> Action {
    if let Some(reason) = session {
        // Pause once. Already paused (for this or for another reason, such as no permission): nothing to add.
        return if paused.is_none() {
            Action::Pause(reason.to_string())
        } else {
            Action::None
        };
    }
    if paused == Some(LOCKED) || paused == Some(LOGIN_WINDOW) {
        return Action::Resume; // only a pause the session caused ends with it; no permission stays paused
    }
    if paused.is_none() && capturing && since_last_sent >= HEARTBEAT_MICROS {
        return Action::Heartbeat;
    }
    Action::None
}
