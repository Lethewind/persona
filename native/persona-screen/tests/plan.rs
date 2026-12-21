//! The source's decisions from a client's start: codec, size, frame rate, bitrate; the configuration gate; and the
//! once-a-second check. Ported from the Swift tests in apple/Packages/PersonaScreenCore/Tests.

use persona_screen::plan::{self, Action};

fn offered(list: &[&str]) -> Vec<String> {
    list.iter().map(|s| s.to_string()).collect()
}

#[test]
fn codec_is_the_clients_first_choice_the_helper_can_encode() {
    let both = offered(&["hevc", "h264"]);
    assert_eq!(plan::codec(&offered(&["hevc", "h264"]), &both), "hevc");
    assert_eq!(plan::codec(&offered(&["h264", "hevc"]), &both), "h264");
    assert_eq!(
        plan::codec(&offered(&["av1", "HEVC"]), &both),
        "hevc",
        "unknown codecs skipped, case ignored"
    );
    assert_eq!(
        plan::codec(&offered(&["hevc"]), &offered(&["h264"])),
        "h264",
        "no HEVC encoder: H.264"
    );
}

#[test]
fn codec_falls_back_to_h264() {
    let both = offered(&["hevc", "h264"]);
    assert_eq!(plan::codec(&[], &both), "h264");
    assert_eq!(plan::codec(&offered(&["av1", "vp9"]), &both), "h264");
}

#[test]
fn size_caps_the_long_edge_and_keeps_the_shape() {
    assert_eq!(plan::size(3840, 2160, 1920), (1920, 1080));
    assert_eq!(plan::size(2160, 3840, 1920), (1080, 1920), "portrait");
    assert_eq!(plan::size(3456, 2234, 1920), (1920, 1240));
}

#[test]
fn size_never_upsamples_and_stays_even() {
    assert_eq!(plan::size(1920, 1080, 3840), (1920, 1080));
    assert_eq!(plan::size(1920, 1080, 0), (1920, 1080), "0: no cap");
    assert_eq!(plan::size(1920, 1080, -1), (1920, 1080));
    assert_eq!(
        plan::size(1001, 777, 0),
        (1000, 776),
        "odd sides are made even"
    );
    let scaled = plan::size(1366, 768, 1001);
    assert_eq!(scaled.0 % 2, 0);
    assert_eq!(scaled.1 % 2, 0);
    assert!(scaled.0 <= 1001);
    assert_eq!(plan::size(0, 0, 100), (2, 2), "no display size");
    assert_eq!(plan::size(4000, 1, 400), (400, 2), "a sliver stays 2 high");
}

#[test]
fn size_from_a_scale() {
    let points = (1512, 982);
    let retina = (3024, 1964);
    assert_eq!(
        plan::size_for_scale(points, retina, Some(2.0), 0),
        (3024, 1964),
        "native pixels"
    );
    assert_eq!(
        plan::size_for_scale(points, retina, Some(2.0), 2868),
        (2868, 1862),
        "the client's cap"
    );
    assert_eq!(
        plan::size_for_scale(points, retina, Some(1.5), 2868),
        (2268, 1472)
    );
    assert_eq!(
        plan::size_for_scale(points, retina, Some(1.0), 2868),
        (1512, 982)
    );
    assert_eq!(
        plan::size_for_scale(points, retina, Some(3.0), 0),
        (3024, 1964),
        "never past the pixels"
    );
    assert_eq!(
        plan::size_for_scale(points, retina, None, 1920),
        (1920, 1246),
        "no scale: the pixels"
    );
    let plain = (1920, 1080);
    assert_eq!(
        plan::size_for_scale(plain, plain, Some(2.0), 2868),
        (1920, 1080),
        "a 1x display"
    );
    assert_eq!(
        plan::size_for_scale(plain, plain, Some(0.01), 0),
        (480, 270),
        "clamped to 0.25"
    );
    assert_eq!(
        plan::size_for_scale((0, 0), plain, Some(1.0), 0),
        (1920, 1080),
        "no points: pixels"
    );
}

#[test]
fn frame_rate_bitrate_cap_and_band_floor() {
    assert_eq!(plan::fps(60), 60);
    assert_eq!(plan::fps(120), 60);
    assert_eq!(plan::fps(0), 1);
    assert_eq!(plan::fps(15), 15);

    assert_eq!(plan::cap_kbps(12_000), 12_000);
    assert_eq!(
        plan::cap_kbps(50),
        plan::MIN_KBPS,
        "a cap below the floor is the floor"
    );
    assert_eq!(
        plan::cap_kbps(0),
        plan::MAX_KBPS,
        "0: no cap from the client"
    );
    assert_eq!(plan::cap_kbps(999_999), plan::MAX_KBPS);
    assert_eq!(
        plan::initial_kbps(12_000),
        plan::START_KBPS,
        "starts below a high cap"
    );
    assert_eq!(
        plan::initial_kbps(1_500),
        1_500,
        "Low Data Mode: starts at the cap"
    );

    assert_eq!(plan::floor_kbps(2_000, 8_000), 2_000);
    assert_eq!(
        plan::floor_kbps(50, 8_000),
        plan::MIN_KBPS,
        "never below the helper's floor"
    );
    assert_eq!(
        plan::floor_kbps(9_000, 8_000),
        8_000,
        "never above the ceiling"
    );
}

#[test]
fn large_sizes_do_not_overflow() {
    assert_eq!(
        plan::size(1_000_000_000_000, 500_000_000_000, 200_000_000_000),
        (200_000_000_000, 100_000_000_000)
    );
    // (2^32 - 1) * (2^32 + 1) = 2^64 - 1, plus (2^32 + 2) / 2 carries out of a u64.
    let carry = 1i64 << 32;
    assert_eq!(
        plan::size(carry + 2, carry - 1, carry + 1),
        (carry, carry - 2)
    );
    let max = plan::size(i64::MAX, i64::MAX - 1, i64::MAX - 2);
    assert_eq!(max.0, (i64::MAX - 2) & !1);
    assert_eq!(max.1, (i64::MAX - 2) & !1);
    let huge = plan::size_for_scale((i64::MAX, i64::MAX / 2), (i64::MAX, i64::MAX), Some(4.0), 0);
    assert_eq!(huge.0, i64::MAX & !1);
    assert_eq!(
        plan::size_for_scale((i64::MAX / 2, i64::MAX / 2), (4000, 2000), Some(4.0), 1920),
        (1920, 960)
    );
}

#[test]
fn a_configuration_change_before_capture_starts_waits_and_goes_once() {
    let mut gate = plan::ConfigGate::new();
    assert!(
        !gate.changed(),
        "the first tier's update, right after hello: not before capture runs"
    );
    assert!(
        !gate.changed(),
        "a second change waits with it: the configuration applied is the latest"
    );
    assert!(gate.capture_started(), "applied once capture has started");
    assert!(!gate.pending());
    assert!(gate.changed(), "later changes go at once");

    let mut gate = plan::ConfigGate::new();
    assert!(!gate.capture_started());
    assert!(gate.started());

    let mut gate = plan::ConfigGate::new();
    gate.capture_started();
    gate.reset();
    assert!(!gate.changed(), "a restarted capture waits again");
    gate.reset();
    assert!(!gate.capture_started(), "a reset drops a waiting change");
}

#[test]
fn the_once_a_second_check() {
    let second = 1_000_000u64;
    assert_eq!(
        plan::decide(None, None, true, second + 1),
        Action::Heartbeat
    );
    assert_eq!(plan::decide(None, None, true, second), Action::Heartbeat);
    assert_eq!(
        plan::decide(None, None, true, second / 2),
        Action::None,
        "a frame went out within the second"
    );
    assert_eq!(
        plan::decide(None, None, false, 5 * second),
        Action::None,
        "no stream yet: nothing to keep alive"
    );
    assert_eq!(
        plan::decide(None, Some(plan::PERMISSION), false, 5 * second),
        Action::None,
        "paused: no heartbeats"
    );
    // Locking pauses once; unlocking resumes; a pause no session caused stays.
    assert_eq!(
        plan::decide(Some(plan::LOCKED), None, true, 0),
        Action::Pause(plan::LOCKED.to_string())
    );
    assert_eq!(
        plan::decide(Some(plan::LOCKED), Some(plan::LOCKED), false, 0),
        Action::None
    );
    assert_eq!(
        plan::decide(None, Some(plan::LOCKED), false, 0),
        Action::Resume
    );
    assert_eq!(
        plan::decide(None, Some(plan::LOGIN_WINDOW), false, 0),
        Action::Resume
    );
    assert_eq!(
        plan::decide(None, Some(plan::PERMISSION), false, 0),
        Action::None
    );
}
