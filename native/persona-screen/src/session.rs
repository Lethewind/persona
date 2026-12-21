//! The frame loop: it ties a capture backend and an encoder backend to the decisions in plan, rate, refinement and
//! timing, and answers the client's messages. Ported from the Mac's ScreenCaptureSource (ScreenCaptureKit +
//! VideoToolbox), with the backends behind traits so the same loop runs over DXGI + Media Foundation on Windows and
//! over the synthetic backends in tests.
//!
//! It answers start with hello, then encoding, then format and a keyframe, then a frame for each screen change, and a
//! heartbeat each second nothing changed. It pauses when the session locks, the display is gone, or the encoder
//! cannot be made, and on resume it sends resumed and starts again with a keyframe. A new size or frame rate applies
//! to the running stream (a new encoder for a new size, then format and a keyframe; no new hello).

use std::collections::HashSet;
use std::time::{Duration, Instant};

use crate::capture::{Capture, CaptureConfig, Frame as Picture};
use crate::encode::{EncodeOptions, Encoded, Encoder, EncoderConfig};
use crate::plan::{self, Action, ConfigGate};
use crate::rate::{RateController, CUT_ABOVE_MICROS};
use crate::refinement::Refinement;
use crate::source::{Emitter, ScreenSource};
use crate::timing::TimingWindow;
use crate::wire::{
    Encoding, Format, Frame as WireFrame, Heartbeat, Hello, Message, Paused, Report, Start, Update,
    FLAG_KEYFRAME, FLAG_REFINEMENT, PROTOCOL_VERSION,
};

pub struct LiveSource<C: Capture, E: Encoder> {
    capture: C,
    encoder: E,
    emitter: Emitter,
    available_codecs: Vec<String>,
    /// The client's request, with its updates applied; none before start and after stop.
    request: Option<Start>,
    /// Why capture is stopped, as sent in paused; none while it runs (or before it starts).
    paused_reason: Option<String>,
    /// The client asked to pause (update.paused): no capture, and no paused message, since it knows.
    user_paused: bool,
    capturing: bool,
    codec: String,
    display_points: Option<(i64, i64)>,
    display_pixels: Option<(i64, i64)>,
    /// The size the encoder makes now.
    encoded_size: Option<(i64, i64)>,
    fps: i64,
    rate: RateController,
    timing: TimingWindow,
    refiner: Refinement,
    /// The frame numbers of refinement passes the client has not reported on yet.
    refinement_frames: HashSet<u32>,
    gate: ConfigGate,
    /// The last frame's number; frames count from 1 for the whole helper run.
    number: u32,
    /// When the last frame or heartbeat went out, microseconds on the monotonic clock.
    last_sent: u64,
    parameter_sets: Vec<Vec<u8>>,
    want_keyframe: bool,
    /// The last encoding sent, so an update that changed nothing sends none.
    announced: Option<Encoding>,
    /// The latest picture captured (sent or skipped): what a still moment refines.
    latest_frame: Option<Picture>,
    /// When refine_tick and tick next run, microseconds on the monotonic clock (pump() drives them).
    next_refine_at: u64,
    next_tick_at: u64,
}

impl<C: Capture, E: Encoder> LiveSource<C, E> {
    pub fn new(capture: C, encoder: E, emitter: Emitter) -> Self {
        let available_codecs = encoder.codecs();
        Self {
            capture,
            encoder,
            emitter,
            available_codecs,
            request: None,
            paused_reason: None,
            user_paused: false,
            capturing: false,
            codec: "h264".to_string(),
            display_points: None,
            display_pixels: None,
            encoded_size: None,
            fps: 30,
            rate: RateController::new(0),
            timing: TimingWindow::new(),
            refiner: Refinement::new(),
            refinement_frames: HashSet::new(),
            gate: ConfigGate::new(),
            number: 0,
            last_sent: 0,
            parameter_sets: Vec::new(),
            want_keyframe: true,
            announced: None,
            latest_frame: None,
            next_refine_at: 0,
            next_tick_at: 0,
        }
    }

    /// The backends this source drives.
    pub fn backends(&self) -> (&C, &E) {
        (&self.capture, &self.encoder)
    }

    /// The backends this source drives, mutably.
    pub fn backends_mut(&mut self) -> (&mut C, &mut E) {
        (&mut self.capture, &mut self.encoder)
    }

    /// Refinement runs for a client that set a bitrate band (quality tiers).
    fn refining(&self) -> bool {
        self.request.as_ref().map(|r| r.tiered()).unwrap_or(false)
    }

    /// The last frame number sent.
    pub fn frames_sent(&self) -> u32 {
        self.number
    }

    /// Why capture is stopped, as sent in paused; none while it runs.
    pub fn paused_reason(&self) -> Option<&str> {
        self.paused_reason.as_deref()
    }

    /// One captured picture, at "now". The capture thread calls this for every picture the backend delivers.
    pub fn on_frame(&mut self, frame: Picture, now: u64) {
        if !self.capturing {
            return;
        }
        let captured = frame.captured_micros;
        let capture_micros = now.wrapping_sub(captured) as i64;
        let refining = self.refining();
        if refining {
            self.refiner.changed(now);
        }
        if !self.rate.admit(now) {
            self.timing.skipped_frame();
            if refining {
                self.latest_frame = Some(frame);
            }
            return;
        }
        let options = EncodeOptions {
            force_keyframe: self.want_keyframe,
            kbps: None,
        };
        self.want_keyframe = false;
        self.timing.encoder_holds(1);
        let started = Instant::now();
        let result = self.encoder.encode(&frame, &options);
        let encode_micros = started.elapsed().as_micros() as i64;
        if refining {
            self.latest_frame = Some(frame);
        }
        match result {
            Ok(encoded) => {
                self.send_encoded(encoded, captured, capture_micros, encode_micros, false, now)
            }
            Err(e) => eprintln!("persona-screen: encode failed: {e:?}"),
        }
    }

    /// Every 100 ms: an idle refinement pass when one is due and the link is calm.
    pub fn refine_tick(&mut self, now: u64) {
        if !self.refining() || self.user_paused || self.paused_reason.is_some() || !self.capturing {
            return;
        }
        let calm = self.rate.calm();
        let due = self
            .latest_frame
            .as_ref()
            .map(|_| self.refiner.due(now, calm))
            .unwrap_or(false);
        if !due {
            return;
        }
        self.refiner.passed(now);
        let options = EncodeOptions {
            force_keyframe: self.want_keyframe,
            kbps: Some(Refinement::kbps(self.rate.kbps())),
        };
        self.want_keyframe = false;
        let started = Instant::now();
        let result = match self.latest_frame.as_ref() {
            Some(frame) => self.encoder.encode(frame, &options),
            None => return,
        };
        let encode_micros = started.elapsed().as_micros() as i64;
        match result {
            Ok(encoded) => self.send_encoded(encoded, now, 0, encode_micros, true, now),
            Err(_) => self.refiner.dropped(),
        }
    }

    /// Once a second: the second's timing, a pause when the session locks, a resume when it unlocks, and a heartbeat
    /// while the screen is still.
    pub fn tick(&mut self, now: u64) {
        if self.request.is_none() || self.user_paused {
            return;
        }
        if self.paused_reason.is_none() {
            if let Some(timing) = self.timing.take(now, Some(self.rate.kbps())) {
                self.emitter.emit(&Message::Timing(timing));
            }
        }
        let session = self.capture.session_reason();
        let action = plan::decide(
            session.as_deref(),
            self.paused_reason.as_deref(),
            self.capturing,
            now.wrapping_sub(self.last_sent),
        );
        match action {
            Action::None => {}
            Action::Pause(reason) => self.pause(&reason),
            Action::Resume => {
                self.paused_reason = None;
                self.emitter.emit(&Message::Resumed);
                self.begin(now);
            }
            Action::Heartbeat => {
                self.emitter.emit(&Message::Heartbeat(Heartbeat {
                    last: self.number as i64,
                }));
                self.last_sent = now;
            }
        }
    }

    /// (Re)opens capture for the current request: a fresh encoder, then hello, then frames. Pauses instead when it
    /// cannot.
    fn begin(&mut self, now: u64) {
        self.stop_capture();
        let Some(request) = self.request.clone() else {
            return;
        };
        if let Some(reason) = self.capture.session_reason() {
            return self.pause(&reason);
        }
        let displays = match self.capture.displays() {
            Ok(displays) => displays,
            Err(e) => {
                eprintln!("persona-screen: no displays to capture: {e:?}");
                return self.pause(e.reason());
            }
        };
        let wanted = request
            .display
            .or_else(|| displays.iter().find(|d| d.main).map(|d| d.id));
        let Some(display) = wanted
            .and_then(|id| displays.iter().find(|d| d.id == id))
            .cloned()
        else {
            return self.pause(plan::DISPLAY_GONE);
        };
        let size = plan::size_for_scale(
            display.points,
            display.pixels,
            request.scale,
            request.max_size,
        );
        let fps = plan::fps(request.fps);
        let mut codec = plan::codec(&request.codecs, &self.available_codecs);
        let mut encoder_config = EncoderConfig {
            codec: codec.clone(),
            width: size.0 as u32,
            height: size.1 as u32,
            fps: fps as u32,
            kbps: self.rate.kbps(),
        };
        let mut error = self.encoder.configure(&encoder_config).err();
        let mut configured = error.is_none();
        if !configured && codec == "hevc" {
            // No HEVC encoder here: H.264 High, which every client decodes.
            codec = "h264".to_string();
            encoder_config.codec = codec.clone();
            error = self.encoder.configure(&encoder_config).err();
            configured = error.is_none();
        }
        if !configured {
            eprintln!(
                "persona-screen: no {codec} encoder at {}x{}: {error:?}",
                encoder_config.width, encoder_config.height
            );
            return self.pause(plan::BUSY);
        }
        let capture_config = CaptureConfig {
            width: size.0 as u32,
            height: size.1 as u32,
            fps: fps as u32,
        };
        if let Err(e) = self.capture.open(display.id, &capture_config) {
            self.encoder.close();
            eprintln!(
                "persona-screen: capture open failed on display {}: {e:?}",
                display.id
            );
            return self.pause(e.reason());
        }
        self.codec = codec.clone();
        self.display_points = Some(display.points);
        self.display_pixels = Some(display.pixels);
        self.encoded_size = Some(size);
        self.fps = fps;
        self.parameter_sets.clear();
        self.want_keyframe = true;
        self.paused_reason = None;
        self.capturing = true;
        self.emitter.emit(&Message::Hello(Hello {
            version: PROTOCOL_VERSION,
            codec,
            display: display.id,
            width: size.0,
            height: size.1,
            rect: None,
            features: Some(plan::features()),
            points: Some(vec![display.points.0, display.points.1]),
            pixels: Some(vec![display.pixels.0, display.pixels.1]),
            encoder: Some("hardware".to_string()),
            fallback: None,
        }));
        self.announced = None;
        self.announce();
        self.last_sent = now;
        self.gate.reset();
        // Capture is open, so a configuration that arrives later applies at once.
        self.gate.capture_started();
    }

    /// Stops the capture backend and the encoder, if any.
    fn stop_capture(&mut self) {
        self.capturing = false;
        self.gate.reset();
        self.timing = TimingWindow::new();
        self.capture.close();
        self.encoder.close();
        self.encoded_size = None;
        self.latest_frame = None;
        self.refiner.reset();
        self.refinement_frames.clear();
    }

    /// Stops capture and tells the client why, once per reason.
    fn pause(&mut self, reason: &str) {
        self.stop_capture();
        if self.paused_reason.as_deref() == Some(reason) {
            return;
        }
        self.paused_reason = Some(reason.to_string());
        self.emitter.emit(&Message::Paused(Paused {
            reason: reason.to_string(),
        }));
    }

    /// A new size or frame rate for the running capture, without a new capture or hello. A new size gets a new
    /// encoder. Not capturing (paused, or still opening): nothing now, the next begin opens at the new size.
    fn reconfigure(&mut self, resized: bool, fps_changed: bool, now: u64) {
        if !self.capturing {
            return;
        }
        let Some(request) = self.request.clone() else {
            return;
        };
        let fps = plan::fps(request.fps);
        let mut changed = fps_changed;
        let mut size = self.encoded_size.unwrap_or((2, 2));
        if resized {
            if let (Some(points), Some(pixels)) = (self.display_points, self.display_pixels) {
                let wanted = plan::size_for_scale(points, pixels, request.scale, request.max_size);
                if self.encoded_size != Some(wanted) {
                    let config = EncoderConfig {
                        codec: self.codec.clone(),
                        width: wanted.0 as u32,
                        height: wanted.1 as u32,
                        fps: fps as u32,
                        kbps: self.rate.kbps(),
                    };
                    if self.encoder.configure(&config).is_err() {
                        // No encoder at that size: start over, which pauses if it still cannot.
                        return self.begin(now);
                    }
                    self.encoded_size = Some(wanted);
                    self.want_keyframe = true;
                    // A still screen sends no frame at the new size: the first refinement pass carries its keyframe.
                    self.refiner.changed(now);
                    size = wanted;
                    changed = true;
                }
            }
        }
        if !changed {
            return;
        }
        self.fps = fps;
        if self.gate.changed() {
            let config = CaptureConfig {
                width: size.0 as u32,
                height: size.1 as u32,
                fps: fps as u32,
            };
            let _ = self.capture.reconfigure(&config);
        }
    }

    /// Tells the client what the encoder runs at now (encoding), when that changed since it last said.
    fn announce(&mut self) {
        if !self.capturing {
            return;
        }
        let Some(size) = self.encoded_size else {
            return;
        };
        let Some(request) = self.request.as_ref() else {
            return;
        };
        let now = Encoding {
            width: size.0,
            height: size.1,
            fps: plan::fps(request.fps),
            scale: request.scale,
            min_kbps: self.rate.floor_kbps(),
            max_kbps: self.rate.cap(),
        };
        if self.announced.as_ref() == Some(&now) {
            return;
        }
        self.announced = Some(now.clone());
        self.emitter.emit(&Message::Encoding(now));
    }

    /// One encoded picture: format first when the parameter sets changed, then the frame.
    fn send_encoded(
        &mut self,
        encoded: Encoded,
        captured: u64,
        capture_micros: i64,
        encode_micros: i64,
        refinement: bool,
        now: u64,
    ) {
        if !encoded.parameter_sets.is_empty() && encoded.parameter_sets != self.parameter_sets {
            self.parameter_sets = encoded.parameter_sets.clone();
            self.emitter.emit(&Message::Format(Format {
                parameter_sets: encoded.parameter_sets,
            }));
        }
        self.number = self.number.wrapping_add(1);
        let mut flags = if encoded.keyframe { FLAG_KEYFRAME } else { 0 };
        if refinement {
            flags |= FLAG_REFINEMENT;
            self.refinement_frames.insert(self.number);
        }
        let writing = Instant::now();
        self.emitter.emit(&Message::Frame(WireFrame {
            number: self.number,
            capture_micros: captured,
            flags,
            sample: encoded.sample.clone(),
        }));
        // The write waits while the stream's window is full: how long is the link pushing back.
        let blocked_micros = writing.elapsed().as_micros() as i64;
        self.last_sent = now;
        self.timing.sent(
            self.number,
            now,
            capture_micros,
            encode_micros,
            encoded.sample.len() as i64,
            blocked_micros,
            refinement,
        );
    }
}

impl<C: Capture, E: Encoder> ScreenSource for LiveSource<C, E> {
    fn start(&mut self, start: &Start, now: u64) {
        self.request = Some(start.clone());
        self.rate = RateController::new(start.max_kbps);
        if start.tiered() || start.target_kbps.is_some() {
            self.rate.set_band(start.min_kbps, None, start.target_kbps);
        }
        self.user_paused = false;
        self.paused_reason = None;
        self.begin(now);
    }

    fn update(&mut self, update: &Update, now: u64) {
        let Some(mut request) = self.request.clone() else {
            return;
        };
        let mut restart = false;
        if let Some(display) = update.display {
            if Some(display) != request.display {
                request.display = Some(display);
                restart = true;
            }
        }
        if let Some(codecs) = &update.codecs {
            if *codecs != request.codecs {
                request.codecs = codecs.clone();
                restart = restart || plan::codec(codecs, &self.available_codecs) != self.codec;
            }
        }
        let mut resized = false;
        if let Some(max_size) = update.max_size {
            if max_size != request.max_size {
                request.max_size = max_size;
                resized = true;
            }
        }
        if let Some(scale) = update.scale {
            if Some(scale) != request.scale {
                request.scale = Some(scale);
                resized = true;
            }
        }
        let fps_changed = update.fps.map(|f| f != request.fps).unwrap_or(false);
        if let Some(f) = update.fps {
            request.fps = f;
        }
        if let Some(k) = update.max_kbps {
            request.max_kbps = k;
        }
        if let Some(k) = update.min_kbps {
            request.min_kbps = Some(k);
        }
        if update.max_kbps.is_some() || update.min_kbps.is_some() || update.target_kbps.is_some() {
            if let Some(kbps) =
                self.rate
                    .set_band(update.min_kbps, update.max_kbps, update.target_kbps)
            {
                let _ = self.encoder.set_bitrate(kbps);
            }
        }
        // Another route: its one-way delay is its own, so the queueing delay is measured from it afresh.
        if let Some(path) = &update.path {
            self.rate.path_changed();
            request.path = Some(path.clone());
        }
        self.request = Some(request);

        if update.paused == Some(true) {
            if !self.user_paused {
                self.user_paused = true;
                self.stop_capture();
            }
            return;
        }
        if update.paused == Some(false) && self.user_paused {
            self.user_paused = false;
            self.begin(now);
            return;
        }
        if self.user_paused {
            return;
        }
        if restart {
            self.begin(now); // a new display or codec: a new capture, hello and all
            return;
        }
        if resized || fps_changed {
            self.reconfigure(resized, fps_changed, now);
        }
        self.announce();
    }

    fn request_keyframe(&mut self) {
        self.want_keyframe = true;
    }

    fn receive(&mut self, report: &Report, now: u64) {
        self.timing.reported(report.last_frame, now);
        let refinement = self.refinement_frames.remove(&report.last_frame);
        // A pass that came back queued: the link has no room for more of them now.
        if refinement {
            if let Some(queue) = self.rate.queueing_of(report) {
                if queue > CUT_ABOVE_MICROS {
                    self.refiner.queued();
                }
            }
        }
        let decision = self.rate.receive(report, now, refinement);
        if let Some(kbps) = decision.kbps {
            let _ = self.encoder.set_bitrate(kbps);
        }
        if decision.keyframe {
            self.want_keyframe = true;
        }
    }

    fn stop(&mut self) {
        self.stop_capture();
        self.request = None;
    }

    fn pump(&mut self, now: u64) {
        if self.capturing {
            match self.capture.next_frame(Duration::from_millis(5)) {
                Ok(Some(mut frame)) => {
                    frame.captured_micros = now;
                    self.on_frame(frame, now);
                }
                Ok(None) => {}
                Err(e) => {
                    eprintln!("persona-screen: capture failed: {e:?}");
                    self.pause(e.reason());
                }
            }
        }
        if now >= self.next_refine_at {
            self.next_refine_at = now + 100_000;
            self.refine_tick(now);
        }
        if now >= self.next_tick_at {
            self.next_tick_at = now + 1_000_000;
            self.tick(now);
        }
    }
}
