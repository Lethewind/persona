//! Idle refinement: three passes after the screen stops, only while the link is calm, their reports kept out of the
//! rate controller's numbers. Ported from RefinementTests.swift in apple/Packages/PersonaScreenCore/Tests.

use persona_screen::plan;
use persona_screen::rate::{RateController, CUT_ABOVE_MICROS};
use persona_screen::refinement::{Refinement, ATTEMPTS, PASSES};
use persona_screen::wire::{Report, FLAG_DECODING_ERROR};

const MS: u64 = 1_000;

#[test]
fn three_passes_after_the_screen_stops() {
    let mut r = Refinement::new();
    assert!(!r.due(0, true), "nothing changed yet: nothing to refine");
    r.changed(1_000 * MS);
    assert!(!r.due(1_299 * MS, true));
    assert!(r.due(1_300 * MS, true));
    r.passed(1_300 * MS);
    assert!(!r.due(1_499 * MS, true));
    assert!(r.due(1_500 * MS, true));
    r.passed(1_500 * MS);
    r.passed(1_700 * MS);
    assert_eq!(r.done(), PASSES);
    assert!(
        !r.due(5_000 * MS, true),
        "three passes, then nothing until the next change"
    );
}

#[test]
fn a_change_starts_over_and_a_queue_stops() {
    let mut r = Refinement::new();
    r.changed(0);
    r.passed(300 * MS);
    r.changed(400 * MS);
    assert!(!r.due(600 * MS, true), "300 ms from the new change");
    assert!(r.due(700 * MS, true));
    assert!(!r.due(700 * MS, false), "never on a link with a queue");
    r.passed(700 * MS);
    r.queued();
    assert!(
        !r.due(2_000 * MS, true),
        "a pass came back queued: no more this time"
    );
    r.reset();
    assert!(
        !r.due(9_000 * MS, true),
        "capture stopped: nothing to refine"
    );
}

#[test]
fn a_dropped_pass_is_tried_again() {
    let mut r = Refinement::new();
    r.changed(0);
    let mut at = 300 * MS;
    let mut sent = 0;
    for attempt in 0..20 {
        if !r.due(at, true) {
            break;
        }
        r.passed(at);
        if attempt < 5 {
            r.dropped();
        } else {
            sent += 1;
        }
        at += 200 * MS;
    }
    assert_eq!(sent, PASSES, "five dropped, then three that went out");
    assert_eq!(r.done(), PASSES);

    let mut never = Refinement::new();
    never.changed(0);
    let mut tries = 0;
    let mut at = 300 * MS;
    while never.due(at, true) && tries < 100 {
        never.passed(at);
        never.dropped();
        tries += 1;
        at += 200 * MS;
    }
    assert_eq!(
        tries, ATTEMPTS,
        "a budget that never clears: it stops trying"
    );
}

#[test]
fn a_boosted_bitrate_stays_in_the_helpers_range() {
    assert_eq!(Refinement::kbps(1_000), 4_000);
    assert_eq!(Refinement::kbps(20_000), plan::MAX_KBPS);
    assert_eq!(Refinement::kbps(10), plan::MIN_KBPS);
    assert_eq!(Refinement::kbps(i64::MAX), plan::MAX_KBPS);
    assert_eq!(Refinement::kbps(i64::MIN), plan::MIN_KBPS);
}

#[test]
fn a_backward_clock_does_not_trigger_a_premature_pass() {
    let mut r = Refinement::new();
    r.changed(1_000 * MS);
    assert!(!r.due(900 * MS, true));
    assert!(r.due(1_300 * MS, true));
    r.passed(1_300 * MS);
    assert!(!r.due(1_200 * MS, true));
    assert!(r.due(1_500 * MS, true));
}

fn report(frame: u32, capture: u64, queue: u64, bytes: u32) -> Report {
    Report {
        last_frame: frame,
        capture_micros: capture,
        arrival_micros: capture + 5_000 + queue + 3_000_000_000,
        bytes_since_last: bytes,
        flags: 0,
    }
}

#[test]
fn a_refinement_report_changes_nothing_but_a_keyframe() {
    let mut rate = RateController::new(12_000);
    rate.set_band(Some(1_000), Some(12_000), Some(3_000));
    let now = 10_000 * MS;
    rate.receive(&report(1, now, 0, 20_000), now, false);
    let mut big = report(2, now + 400 * MS, 400 * MS, 400_000);
    assert_eq!(
        rate.queueing_of(&big),
        Some((400 * MS) as i64),
        "it says how queued the pass came back"
    );
    let decision = rate.receive(&big, now + 800 * MS, true);
    assert_eq!(
        decision.kbps, None,
        "a 400 ms pass is no congestion: no cut"
    );
    assert!(!decision.skipping);
    assert!(rate.calm(), "and the link still reads calm");
    big.flags = FLAG_DECODING_ERROR;
    assert!(rate.receive(&big, now + 900 * MS, true).keyframe);
}

#[test]
fn calm_follows_the_last_frames_queue() {
    let mut rate = RateController::new(12_000);
    let now = 10_000 * MS;
    assert!(rate.calm(), "nothing heard: nothing queued");
    rate.receive(&report(1, now, 0, 20_000), now, false);
    rate.receive(
        &report(2, now + 20 * MS, 200 * MS, 20_000),
        now + 230 * MS,
        false,
    );
    assert!(!rate.calm());
    rate.receive(
        &report(3, now + 600 * MS, 100 * MS, 20_000),
        now + 710 * MS,
        false,
    );
    assert!(rate.calm(), "under the cut threshold");
}

#[test]
fn a_still_moment_leaves_the_rate_alone() {
    let mut rate = RateController::new(12_000);
    rate.set_band(Some(1_000), Some(12_000), Some(2_400));
    let mut refine = Refinement::new();
    let mut now = 10_000 * MS;
    for i in 0..30u64 {
        let capture = now + i * 33 * MS;
        rate.receive(
            &report((i + 1) as u32, capture, 0, 10_000),
            capture + 10 * MS,
            false,
        );
        refine.changed(capture);
    }
    now += 1_000 * MS;
    let kbps = rate.kbps();
    let delivered = rate.delivered_kbps();
    let mut passes = 0;
    let mut t = now;
    while t < now + 2_000 * MS {
        if refine.due(t, rate.calm()) {
            refine.passed(t);
            passes += 1;
            let r = report(100 + passes, t, 107 * MS, 40_000);
            if let Some(q) = rate.queueing_of(&r) {
                if q > CUT_ABOVE_MICROS {
                    refine.queued();
                }
            }
            rate.receive(&r, t + 120 * MS, true);
        }
        t += 100 * MS;
    }
    assert_eq!(passes as i64, PASSES);
    assert_eq!(rate.kbps(), kbps, "no cut and no raise from the passes");
    assert_eq!(
        rate.delivered_kbps(),
        delivered,
        "nor a delivered rate taken from them"
    );
}
