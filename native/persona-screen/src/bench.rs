//! --bench <seconds>: run the capture and encode path on this machine for a while and print what happened.
//!
//! It is the one-command check for a real Windows machine. It opens the capture, runs the video processor and the
//! hardware encoder through the same frame loop a stream uses, answers each frame with a receiver report as a client
//! on a fast link would, and reports the negotiated codec and size, the frames and bytes that went out, the helper's
//! own capture and encode medians, and whether capture paused (and why). No node, hub or client is involved.

use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use crate::source::ScreenSource;
use crate::wire::{Message, Parser, Report, Start};

#[derive(Debug, Default, Clone, PartialEq)]
pub struct BenchSummary {
    /// What the helper said it encodes: the codec and size from hello, then encoding.
    pub codec: Option<String>,
    pub size: Option<(i64, i64)>,
    pub frames: u64,
    pub keyframes: u64,
    pub bytes: u64,
    /// The helper's own encode median from its last timing message.
    pub encode_ms: Option<f64>,
    /// The median cost of one frame end to end here: capture, the GPU conversion, the encode and the emit.
    pub frame_ms: Option<f64>,
    /// Why capture stopped early, if it did (locked, login_window, permission, display_gone, busy).
    pub paused: Option<String>,
    pub elapsed_ms: u64,
}

impl BenchSummary {
    /// The average bitrate that went out, in kbit/s.
    pub fn kbps(&self) -> u64 {
        if self.elapsed_ms == 0 {
            0
        } else {
            self.bytes * 8 / self.elapsed_ms
        }
    }

    /// Frames per second that went out.
    pub fn fps(&self) -> u64 {
        if self.elapsed_ms == 0 {
            0
        } else {
            self.frames * 1_000 / self.elapsed_ms
        }
    }
}

/// Runs the bench for "seconds" and returns what happened. "sink" is the buffer "source" writes its messages to.
pub fn run(
    mut source: Box<dyn ScreenSource + Send>,
    sink: Arc<Mutex<Vec<u8>>>,
    seconds: u64,
    display: Option<i64>,
    codec: Option<&str>,
) -> BenchSummary {
    let clock = Instant::now();
    let now = |clock: &Instant| clock.elapsed().as_micros() as u64;
    source.start(
        &Start {
            display,
            max_size: 1920,
            fps: 60,
            max_kbps: 12_000,
            codecs: match codec {
                Some(codec) => vec![codec.to_string()],
                None => vec!["hevc".to_string(), "h264".to_string()],
            },
            scale: None,
            min_kbps: None,
            target_kbps: None,
            path: None,
        },
        now(&clock),
    );
    let mut summary = BenchSummary::default();
    let mut parser = Parser::new();
    let mut frame_costs: Vec<f64> = Vec::new();
    let deadline = Duration::from_secs(seconds.max(1));
    while clock.elapsed() < deadline && summary.paused.is_none() {
        let pumped = Instant::now();
        source.pump(now(&clock));
        frame_costs.push(pumped.elapsed().as_secs_f64() * 1000.0);
        let bytes = match sink.lock() {
            Ok(mut buffer) => std::mem::take(&mut *buffer),
            Err(_) => break,
        };
        for raw in parser.push(&bytes).unwrap_or_default() {
            let Ok(message) = Message::decode(raw.kind, &raw.body) else {
                continue;
            };
            match message {
                Message::Hello(hello) => {
                    summary.codec = Some(hello.codec);
                    summary.size = Some((hello.width, hello.height));
                }
                Message::Encoding(encoding) => {
                    summary.size = Some((encoding.width, encoding.height))
                }
                Message::Frame(frame) => {
                    summary.frames += 1;
                    summary.bytes += frame.sample.len() as u64;
                    if frame.keyframe() {
                        summary.keyframes += 1;
                    }
                    // Answer as a client on a fast link would: the frame arrives once it was transmitted. The offset
                    // stands in for the clocks' difference (it cancels in the queueing-delay baseline).
                    let transmit = frame.sample.len() as u64 * 8 * 1000 / 12_000;
                    source.receive(
                        &Report {
                            last_frame: frame.number,
                            capture_micros: frame.capture_micros,
                            arrival_micros: frame.capture_micros + 5_000 + transmit + 3_000_000_000,
                            bytes_since_last: frame.sample.len() as u32,
                            flags: 0,
                        },
                        now(&clock),
                    );
                }
                Message::Timing(timing) => summary.encode_ms = timing.encode_ms,
                Message::Paused(paused) => summary.paused = Some(paused.reason),
                _ => {}
            }
        }
        std::thread::sleep(Duration::from_millis(2));
    }
    source.stop();
    summary.elapsed_ms = clock.elapsed().as_millis() as u64;
    summary.frame_ms = crate::timing::median(&frame_costs);
    summary
}
