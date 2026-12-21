//! The frame loop over the synthetic backends: what a client sees for start, update, keyframe, report, the once-a-second
//! tick and an idle refinement pass.

use std::sync::{Arc, Mutex};

use persona_screen::capture::{Frame as Picture, SyntheticCapture};
use persona_screen::encode::FakeEncoder;
use persona_screen::plan;
use persona_screen::session::LiveSource;
use persona_screen::source::{channel, ScreenSource};
use persona_screen::wire::*;

struct Harness {
    source: LiveSource<SyntheticCapture, FakeEncoder>,
    out: Arc<Mutex<Vec<u8>>>,
    now: u64,
}

impl Harness {
    fn new() -> Self {
        Self::with_encoder(FakeEncoder::default())
    }

    fn with_encoder(encoder: FakeEncoder) -> Self {
        let (emitter, out) = channel();
        Self {
            source: LiveSource::new(SyntheticCapture::new(), encoder, emitter),
            out,
            now: 1_000_000,
        }
    }

    /// Every message the source has written since the last drain.
    fn drain(&mut self) -> Vec<Message> {
        let bytes = std::mem::take(&mut *self.out.lock().unwrap());
        let mut parser = Parser::new();
        parser
            .push(&bytes)
            .unwrap()
            .into_iter()
            .map(|raw| Message::decode(raw.kind, &raw.body).unwrap())
            .collect()
    }

    /// One captured picture, 1/60 s after the last.
    fn picture(&mut self) {
        self.now += 16_666;
        let picture = Picture {
            captured_micros: self.now,
            payload: Box::new(vec![0u8; 4]),
        };
        self.source.on_frame(picture, self.now);
    }
}

fn start(codecs: &[&str]) -> Start {
    Start {
        display: None,
        max_size: 1920,
        fps: 30,
        max_kbps: 4_000,
        codecs: codecs.iter().map(|c| c.to_string()).collect(),
        scale: None,
        min_kbps: None,
        target_kbps: None,
        path: None,
    }
}

fn tiered_start() -> Start {
    Start {
        min_kbps: Some(1_000),
        target_kbps: Some(3_000),
        ..start(&["hevc"])
    }
}

#[test]
fn start_answers_hello_and_encoding_then_format_and_a_keyframe() {
    let mut h = Harness::new();
    h.source.start(&tiered_start(), h.now);
    let messages = h.drain();
    assert_eq!(messages.len(), 2, "{messages:?}");
    let Message::Hello(hello) = &messages[0] else {
        panic!("hello first")
    };
    assert_eq!(hello.version, PROTOCOL_VERSION);
    assert_eq!(hello.codec, "hevc");
    assert_eq!((hello.width, hello.height), (1920, 1080));
    assert_eq!(hello.features.as_deref(), Some(&["tiers".to_string()][..]));
    assert_eq!(hello.points.as_deref(), Some(&[1920, 1080][..]));
    assert_eq!(hello.pixels.as_deref(), Some(&[1920, 1080][..]));
    assert_eq!(hello.encoder.as_deref(), Some("hardware"));
    let Message::Encoding(encoding) = &messages[1] else {
        panic!("encoding second")
    };
    assert_eq!(
        (encoding.width, encoding.height, encoding.fps),
        (1920, 1080, 30)
    );
    assert_eq!((encoding.min_kbps, encoding.max_kbps), (1_000, 4_000));

    h.picture();
    let messages = h.drain();
    assert_eq!(
        messages.len(),
        2,
        "format, then the first frame: {messages:?}"
    );
    let Message::Format(format) = &messages[0] else {
        panic!("format")
    };
    assert_eq!(format.parameter_sets.len(), 3, "HEVC's VPS, SPS and PPS");
    let Message::Frame(frame) = &messages[1] else {
        panic!("frame")
    };
    assert_eq!(frame.number, 1);
    assert!(frame.keyframe());
    assert!(!frame.refinement());

    h.picture();
    let messages = h.drain();
    assert_eq!(
        messages.len(),
        1,
        "the format does not repeat: {messages:?}"
    );
    let Message::Frame(frame) = &messages[0] else {
        panic!("frame")
    };
    assert_eq!(frame.number, 2);
    assert!(!frame.keyframe());
}

#[test]
fn a_still_screen_gets_a_heartbeat_each_second() {
    let mut h = Harness::new();
    h.source.start(&start(&["h264"]), h.now);
    h.picture();
    h.drain();
    h.now += 1_000_000;
    h.source.tick(h.now);
    let messages = h.drain();
    assert_eq!(
        messages.len(),
        2,
        "the second's timing, then the heartbeat: {messages:?}"
    );
    assert!(
        matches!(
            messages.last(),
            Some(Message::Heartbeat(Heartbeat { last: 1 }))
        ),
        "{messages:?}"
    );
    // Half a second later nothing goes: a frame went out within the second.
    h.now += 500_000;
    h.source.tick(h.now);
    assert!(h.drain().is_empty());
}

#[test]
fn timing_goes_out_once_a_second_while_frames_flow() {
    let mut h = Harness::new();
    h.source.start(&tiered_start(), h.now);
    for _ in 0..30 {
        h.picture();
    }
    h.drain();
    // One second after the first picture went out: 30 frames in a one-second window.
    h.now = 1_016_666 + 1_000_000;
    h.source.tick(h.now);
    let messages = h.drain();
    let timing = messages.iter().find_map(|m| match m {
        Message::Timing(t) => Some(t.clone()),
        _ => None,
    });
    let timing = timing.expect("a timing message");
    assert_eq!(timing.fps, 30);
    assert_eq!(timing.target_kbps, Some(3_000));
    assert!(timing.kbps > 0);
    assert!(timing.encode_ms.is_some());
}

#[test]
fn locking_pauses_once_and_unlocking_resumes_with_a_keyframe() {
    let mut h = Harness::new();
    h.source.start(&start(&["h264"]), h.now);
    h.picture();
    h.drain();

    h.source.backends_mut().0.session = Some(plan::LOCKED.to_string());
    h.now += 1_000_000;
    h.source.tick(h.now);
    let messages = h.drain();
    assert!(
        matches!(messages.last(), Some(Message::Paused(Paused { reason })) if reason == plan::LOCKED),
        "{messages:?}"
    );
    assert_eq!(h.source.paused_reason(), Some(plan::LOCKED));
    h.now += 1_000_000;
    h.source.tick(h.now);
    assert!(h.drain().is_empty(), "one pause for the whole lock");

    // Paused: no frames, no heartbeats.
    h.picture();
    assert!(h.drain().is_empty());

    h.source.backends_mut().0.session = None;
    h.now += 1_000_000;
    h.source.tick(h.now);
    let messages = h.drain();
    assert!(
        matches!(messages.first(), Some(Message::Resumed)),
        "{messages:?}"
    );
    assert!(
        matches!(messages.get(1), Some(Message::Hello(_))),
        "{messages:?}"
    );
    assert_eq!(h.source.paused_reason(), None);

    h.picture();
    let messages = h.drain();
    assert!(
        matches!(&messages[..], [Message::Format(_), Message::Frame(f)] if f.keyframe()),
        "{messages:?}"
    );
}

#[test]
fn a_size_change_applies_to_the_running_stream_without_a_new_hello() {
    let mut h = Harness::new();
    h.source.start(&start(&["h264"]), h.now);
    h.picture();
    h.drain();

    h.source.update(
        &Update {
            max_size: Some(1_280),
            fps: Some(60),
            ..Update::default()
        },
        h.now,
    );
    let messages = h.drain();
    assert!(
        matches!(&messages[..], [Message::Encoding(e)] if e.width == 1_280 && e.height == 720 && e.fps == 60),
        "{messages:?}"
    );
    assert!(
        messages.iter().all(|m| !matches!(m, Message::Hello(_))),
        "no new hello: {messages:?}"
    );

    h.picture();
    let messages = h.drain();
    assert!(
        matches!(&messages[..], [Message::Format(_), Message::Frame(f)] if f.keyframe()),
        "{messages:?}"
    );
    let Message::Frame(frame) = &messages[1] else {
        panic!("frame")
    };
    // The fake sample carries the encoder's size: u16 width and height after FAKE + number + keyframe.
    assert_eq!(
        u16::from_be_bytes([frame.sample[9], frame.sample[10]]),
        1_280
    );
}

#[test]
fn a_decoding_error_asks_for_a_keyframe() {
    let mut h = Harness::new();
    h.source.start(&start(&["h264"]), h.now);
    h.picture();
    h.picture();
    let messages = h.drain();
    let Message::Frame(second) = messages.last().unwrap() else {
        panic!("second frame: {messages:?}")
    };
    assert!(!second.keyframe());

    h.source.receive(
        &Report {
            last_frame: second.number,
            capture_micros: second.capture_micros,
            arrival_micros: second.capture_micros + 20_000,
            bytes_since_last: 100,
            flags: FLAG_DECODING_ERROR,
        },
        h.now + 20_000,
    );
    h.picture();
    let messages = h.drain();
    assert!(
        matches!(&messages[..], [Message::Frame(f)] if f.keyframe()),
        "{messages:?}"
    );
}

#[test]
fn a_client_pause_stops_capture_silently_and_unpausing_starts_again() {
    let mut h = Harness::new();
    h.source.start(&start(&["h264"]), h.now);
    h.drain();

    h.source.update(
        &Update {
            paused: Some(true),
            ..Update::default()
        },
        h.now,
    );
    h.picture();
    h.now += 2_000_000;
    h.source.tick(h.now);
    assert!(
        h.drain().is_empty(),
        "the client asked for the pause: no paused message, no heartbeats"
    );

    h.source.update(
        &Update {
            paused: Some(false),
            ..Update::default()
        },
        h.now,
    );
    let messages = h.drain();
    assert!(
        matches!(messages.first(), Some(Message::Hello(_))),
        "{messages:?}"
    );
}

#[test]
fn a_tiered_stream_refines_a_still_screen_and_a_queued_pass_ends_it() {
    let mut h = Harness::new();
    h.source.start(&tiered_start(), h.now);
    h.picture();
    let first = h.drain();
    assert_eq!(first.len(), 4, "hello, encoding, format, frame: {first:?}");
    let Message::Frame(frame) = first.last().unwrap() else {
        panic!("frame")
    };
    // A report on the first frame: the floor the next report's queueing is measured against.
    h.source.receive(
        &Report {
            last_frame: frame.number,
            capture_micros: frame.capture_micros,
            arrival_micros: frame.capture_micros + 5_000 + 3_000_000_000,
            bytes_since_last: 100,
            flags: 0,
        },
        h.now + 5_000,
    );

    // The screen is still: 300 ms later the first pass goes at four times the target bitrate.
    h.now += 300_000;
    h.source.refine_tick(h.now);
    let messages = h.drain();
    let Message::Frame(pass) = &messages[0] else {
        panic!("a refinement frame: {messages:?}")
    };
    assert!(pass.refinement());
    assert_eq!(
        FakeEncoder::sample_keyframe(&pass.sample),
        Some(false),
        "an ordinary still moment's pass is no keyframe"
    );
    let kbps = u32::from_be_bytes([
        pass.sample[13],
        pass.sample[14],
        pass.sample[15],
        pass.sample[16],
    ]);
    assert_eq!(kbps as i64, 3_000 * 4, "four times the target");

    // The client reports the pass 200 ms queued: no more passes until the next change.
    h.source.receive(
        &Report {
            last_frame: pass.number,
            capture_micros: pass.capture_micros,
            arrival_micros: pass.capture_micros + 5_000 + 200_000 + 3_000_000_000,
            bytes_since_last: 40_000,
            flags: 0,
        },
        h.now + 210_000,
    );
    h.now += 300_000;
    h.source.refine_tick(h.now);
    assert!(
        h.drain().is_empty(),
        "a pass that came back queued ends the passes"
    );
}

#[test]
fn a_resize_while_the_screen_is_still_sends_the_keyframe_with_the_first_refinement_pass() {
    let mut h = Harness::new();
    h.source.start(&tiered_start(), h.now);
    h.picture();
    h.drain();
    // A new size and no picture after it: the stream must still start the new size with a keyframe.
    h.source.update(
        &Update {
            max_size: Some(1_280),
            ..Update::default()
        },
        h.now,
    );
    h.drain();
    h.now += 300_000;
    h.source.refine_tick(h.now);
    let messages = h.drain();
    let pass = messages
        .iter()
        .find_map(|m| match m {
            Message::Frame(frame) => Some(frame),
            _ => None,
        })
        .unwrap_or_else(|| panic!("a refinement frame: {messages:?}"));
    assert!(pass.refinement() && pass.keyframe(), "{messages:?}");
}

#[test]
fn without_an_hevc_encoder_the_stream_is_h264() {
    let mut h = Harness::with_encoder(FakeEncoder::new(vec!["h264".to_string()]));
    h.source.start(&start(&["hevc"]), h.now);
    let messages = h.drain();
    let Message::Hello(hello) = &messages[0] else {
        panic!("hello")
    };
    assert_eq!(hello.codec, "h264");
    h.picture();
    let messages = h.drain();
    let Message::Format(format) = &messages[0] else {
        panic!("format")
    };
    assert_eq!(format.parameter_sets.len(), 2, "H.264's SPS and PPS");
}

#[test]
fn no_encoder_pauses_busy_and_a_missing_display_pauses_display_gone() {
    let mut encoder = FakeEncoder::default();
    encoder.fail_configure = true;
    let mut h = Harness::with_encoder(encoder);
    h.source.start(&start(&["h264"]), h.now);
    let messages = h.drain();
    assert!(
        matches!(&messages[..], [Message::Paused(Paused { reason })] if reason == plan::BUSY),
        "{messages:?}"
    );

    let mut h = Harness::new();
    h.source.start(
        &Start {
            display: Some(99),
            ..start(&["h264"])
        },
        h.now,
    );
    let messages = h.drain();
    assert!(
        matches!(&messages[..], [Message::Paused(Paused { reason })] if reason == plan::DISPLAY_GONE),
        "{messages:?}"
    );
}
