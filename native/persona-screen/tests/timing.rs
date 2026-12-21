//! The helper's side of the overlay's latency: medians over a second, the network as half the round trip. Ported from
//! TimingWindowTests.swift in apple/Packages/PersonaScreenCore/Tests.

use persona_screen::timing::{TimingWindow, REMEMBERED};

#[test]
fn a_seconds_medians() {
    let mut w = TimingWindow::new();
    for (i, e) in [4_000i64, 5_000, 6_000, 7_000, 30_000].iter().enumerate() {
        w.sent(
            (i + 1) as u32,
            1_000_000 + i as u64 * 200_000,
            -4_500,
            *e,
            25_000,
            0,
            false,
        );
    }
    w.reported(1, 1_010_000);
    w.reported(2, 1_212_000);
    w.reported(3, 1_414_000);
    let t = w.take(2_000_000, None).expect("timing");
    assert_eq!(
        t.capture_ms,
        Some(0.0),
        "capture before display time counts as 0"
    );
    assert_eq!(
        t.encode_ms,
        Some(6.0),
        "one slow encode does not move the median"
    );
    assert_eq!(t.network_ms, Some(6.0), "half the round trip");
    assert_eq!(t.kbps, 1_000);
    assert_eq!(t.fps, 5);
    assert_eq!(
        t.target_kbps, None,
        "without a target: the message as before"
    );
}

#[test]
fn nothing_went_out_is_no_timing() {
    let mut w = TimingWindow::new();
    assert!(w.take(5_000_000, None).is_none());
    w.sent(1, 5_100_000, 0, 3_000, 100, 0, false);
    assert!(w.take(6_000_000, None).is_some());
    assert!(
        w.take(7_000_000, None).is_none(),
        "a still screen: nothing to say"
    );
}

#[test]
fn a_report_counts_once_and_only_for_a_frame_it_knows() {
    let mut w = TimingWindow::new();
    w.sent(1, 1_000, 0, 1_000, 10, 0, false);
    w.reported(1, 21_000);
    w.reported(1, 99_000);
    w.reported(77, 50_000);
    assert_eq!(w.take(1_001_000, None).unwrap().network_ms, Some(10.0));
}

#[test]
fn old_frames_are_forgotten() {
    let mut w = TimingWindow::new();
    for n in 1..=(REMEMBERED as u32 + 10) {
        w.sent(n, n as u64 * 1_000, 0, 1_000, 1, 0, false);
    }
    w.reported(1, 900_000);
    assert_eq!(w.take(1_000_000, None).unwrap().network_ms, None);
}

#[test]
fn tier_signals() {
    let mut w = TimingWindow::new();
    w.encoder_holds(1);
    w.sent(1, 100_000, 0, 4_000, 1_000, 2_500, false);
    w.encoder_holds(3);
    w.encoder_holds(2);
    w.skipped_frame();
    w.skipped_frame();
    w.sent(2, 200_000, 0, 4_000, 1_000, 10_000, false);
    let mut plain = w.clone();
    let t = w.take(1_100_000, Some(3_000)).unwrap();
    assert_eq!(t.target_kbps, Some(3_000));
    assert_eq!(t.skipped, Some(2));
    assert_eq!(t.blocked_ms, Some(12.5));
    assert_eq!(t.pending, Some(3), "the most at once");
    assert_eq!(
        plain.take(1_100_000, None).unwrap().target_kbps,
        None,
        "without a target: the message as before"
    );
    w.sent(3, 1_200_000, 0, 4_000, 1_000, 0, false);
    let next = w.take(2_100_000, Some(3_000)).unwrap();
    assert_eq!(next.skipped, Some(0), "counted per second");
    assert_eq!(next.pending, Some(0));
    assert_eq!(next.blocked_ms, Some(0.0));
}

#[test]
fn a_refinement_pass_counts_only_its_bytes() {
    let mut w = TimingWindow::new();
    w.sent(1, 100_000, 0, 4_000, 1_000, 0, false);
    w.sent(2, 500_000, 0, 30_000, 9_000, 50_000, true);
    w.reported(2, 900_000);
    let t = w.take(1_100_000, Some(1_000)).unwrap();
    assert_eq!(t.fps, 1);
    assert_eq!(t.encode_ms, Some(4.0));
    assert_eq!(t.network_ms, None);
    assert_eq!(t.kbps, 80);
    assert_eq!(t.blocked_ms, Some(0.0));
}

#[test]
fn the_window_starts_over_at_each_take() {
    let mut w = TimingWindow::new();
    w.sent(1, 0, 0, 9_000, 1_000, 0, false);
    w.take(1_000_000, None);
    w.sent(2, 1_500_000, 0, 3_000, 1_000, 0, false);
    w.sent(3, 1_600_000, 0, 5_000, 1_000, 0, false);
    let t = w.take(2_000_000, None).unwrap();
    assert_eq!(t.encode_ms, Some(4.0), "only this second's frames");
    assert_eq!(t.fps, 2);
    assert_eq!(t.kbps, 16);
}

#[test]
fn extreme_bytes_and_a_tiny_window_do_not_trap() {
    let mut w = TimingWindow::new();
    w.sent(1, 1_000, 0, 1_000, i64::MAX, i64::MAX, false);
    w.sent(2, 1_000, 0, 1_000, i64::MAX, i64::MAX, false);
    w.sent(3, 1_000, 0, 1_000, -50, 0, true);
    let t = w.take(1_001, Some(1_000)).unwrap();
    assert_eq!(t.kbps, i64::MAX);
    assert_eq!(t.fps, 2_000_000);
    assert!(t.blocked_ms.is_some());
}
