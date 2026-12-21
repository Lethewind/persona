//! Bandwidth adaptation from receiver reports. Ported from RateControllerTests.swift in
//! apple/Packages/PersonaScreenCore/Tests: the numbers here are the Swift ones, so the two helpers adapt alike.

use persona_screen::plan;
use persona_screen::rate::RateController;
use persona_screen::wire::{Report, FLAG_DECODING_ERROR};

const SECOND: u64 = 1_000_000;

/// A report whose one-way delay is "offset" (the clocks' difference, any size) plus "queue_ms" of queueing.
fn report(at: u64, queue_ms: i64, offset: i64, decoding_error: bool) -> Report {
    let arrival = (at as i64 + offset + queue_ms * 1000) as u64;
    Report {
        last_frame: 1,
        capture_micros: at,
        arrival_micros: arrival,
        bytes_since_last: 0,
        flags: if decoding_error {
            FLAG_DECODING_ERROR
        } else {
            0
        },
    }
}

fn plain(at: u64, queue_ms: i64) -> Report {
    report(at, queue_ms, 7_000_000_000, false)
}

/// Frames captured every "interval" microseconds, "bytes" each, over a link that carries "kbps": each arrives once the
/// link has carried the ones before it. The second value is when the helper gets the report.
fn over_link(count: usize, start: u64, interval: u64, bytes: u32, kbps: u64) -> Vec<(Report, u64)> {
    let transmit = bytes as u64 * 8 * 1000 / kbps;
    let mut last = 0u64;
    (0..count)
        .map(|i| {
            let capture = start + i as u64 * interval;
            let arrival = (capture + 5_000).max(last + transmit);
            last = arrival;
            let report = Report {
                last_frame: (i + 1) as u32,
                capture_micros: capture,
                arrival_micros: arrival + 7_000_000_000,
                bytes_since_last: bytes,
                flags: 0,
            };
            (report, arrival + 5_000)
        })
        .collect()
}

#[test]
fn starts_at_the_start_bitrate_under_a_cap() {
    assert_eq!(RateController::new(12_000).kbps(), 4_000);
    assert_eq!(RateController::new(1_500).kbps(), 1_500);
}

#[test]
fn raises_ten_percent_after_two_calm_seconds_never_past_the_cap() {
    let mut rate = RateController::new(4_500);
    let mut now = 10 * SECOND;
    let mut raises = Vec::new();
    for _ in 0..(7 * 60) {
        now += SECOND / 60;
        if let Some(k) = rate.receive(&plain(now, 5), now, false).kbps {
            raises.push(k);
        }
    }
    assert_eq!(
        raises,
        vec![4_400, 4_500],
        "+10% each 2 calm seconds, then held at the cap"
    );
    assert_eq!(rate.kbps(), 4_500);
}

#[test]
fn the_clocks_offset_does_not_count() {
    let mut rate = RateController::new(12_000);
    let mut now = 10_000 * SECOND;
    for _ in 0..130 {
        now += SECOND / 60;
        let decision = rate.receive(&report(now, 0, -3_600_000_000, false), now, false);
        assert!(
            decision.kbps.unwrap_or(4_000) >= 4_000,
            "a constant offset is calm, not congested"
        );
    }
    assert!(rate.kbps() > 4_000, "raised after 2 calm seconds");
}

#[test]
fn cuts_thirty_percent_once_for_one_congested_moment() {
    let mut rate = RateController::new(12_000);
    let mut now = 10 * SECOND;
    rate.receive(&plain(now, 0), now, false);
    let mut cuts = Vec::new();
    for _ in 0..20 {
        now += SECOND / 60;
        if let Some(k) = rate.receive(&plain(now, 200), now, false).kbps {
            cuts.push(k);
        }
    }
    assert_eq!(cuts, vec![2_800], "one cut of 30%, held for 500 ms");
    for _ in 0..20 {
        now += SECOND / 60;
        if let Some(k) = rate.receive(&plain(now, 200), now, false).kbps {
            cuts.push(k);
        }
    }
    assert_eq!(cuts, vec![2_800, 1_960]);
}

#[test]
fn never_cuts_below_the_floor() {
    let mut rate = RateController::new(300);
    let mut now = 10 * SECOND;
    rate.receive(&plain(now, 0), now, false);
    let mut kbps = Vec::new();
    for _ in 0..40 {
        now += 100_000;
        if let Some(k) = rate.receive(&plain(now, 300), now, false).kbps {
            kbps.push(k);
        }
    }
    assert_eq!(
        kbps,
        vec![210, plan::MIN_KBPS],
        "cut to 210, then clamped at the floor and held"
    );
    assert_eq!(rate.kbps(), plan::MIN_KBPS);
}

#[test]
fn skips_frames_over_half_a_second_and_probes_until_it_drains() {
    let mut rate = RateController::new(12_000);
    let mut now = 10 * SECOND;
    rate.receive(&plain(now, 0), now, false);
    assert!(rate.admit(now));
    now += 10_000;
    assert!(rate.receive(&plain(now, 600), now, false).skipping);

    let mut admitted = 0;
    for _ in 0..60 {
        now += SECOND / 60;
        if rate.admit(now) {
            admitted += 1;
        }
    }
    assert_eq!(admitted, 4, "a probe each 250 ms");

    now += 10_000;
    assert!(
        rate.receive(&plain(now, 300), now, false).skipping,
        "300 ms: still draining"
    );
    now += 10_000;
    assert!(
        !rate.receive(&plain(now, 100), now, false).skipping,
        "under 150 ms: drained"
    );
    assert!(
        rate.admit(now + 1) && rate.admit(now + 2),
        "every frame goes again"
    );
}

#[test]
fn a_decoding_error_asks_for_a_keyframe() {
    let mut rate = RateController::new(12_000);
    let now = 10 * SECOND;
    assert!(!rate.receive(&plain(now, 0), now, false).keyframe);
    assert!(
        rate.receive(
            &report(now + 1_000, 0, 7_000_000_000, true),
            now + 1_000,
            false
        )
        .keyframe
    );
}

#[test]
fn a_lower_cap_takes_effect_at_once() {
    let mut rate = RateController::new(12_000);
    assert_eq!(
        rate.set_cap(1_500),
        Some(1_500),
        "below the current bitrate: lowered now"
    );
    assert_eq!(rate.kbps(), 1_500);
    assert_eq!(
        rate.set_cap(12_000),
        None,
        "a higher cap is reached by raising"
    );
    assert_eq!(rate.kbps(), 1_500);
}

#[test]
fn an_old_floor_ages_out() {
    let mut rate = RateController::new(12_000);
    let start = 10 * SECOND;
    rate.receive(&plain(start, 0), start, false);
    for s in 1..=10u64 {
        let now = start + s * SECOND;
        rate.receive(&plain(now, 180), now, false);
    }
    assert_eq!(rate.kbps(), plan::MIN_KBPS);
    // The floor is now more than 10 s old: 180 ms is the floor itself, the queue reads empty, and after 2 calm
    // seconds a raise.
    for s in 11..=12u64 {
        let now = start + s * SECOND;
        assert_eq!(
            rate.receive(&plain(now, 180), now, false).kbps,
            None,
            "second {s}: no cut"
        );
    }
    let now = start + 13 * SECOND;
    assert_eq!(
        rate.receive(&plain(now, 180), now, false).kbps,
        Some(220),
        "raised 10% after 2 calm seconds"
    );
}

#[test]
fn a_band_holds_the_bitrate_and_turns_on_tiers() {
    let mut rate = RateController::new(12_000);
    assert!(!rate.tiered());
    assert_eq!(
        rate.set_band(Some(2_000), Some(8_000), Some(9_000)),
        Some(8_000),
        "a target above the band: its ceiling"
    );
    assert!(rate.tiered());
    assert_eq!(rate.floor_kbps(), 2_000);
    assert_eq!(rate.cap(), 8_000);
    assert_eq!(
        rate.set_band(None, None, Some(100)),
        Some(2_000),
        "below it: its floor"
    );
    assert_eq!(
        rate.set_band(Some(2_000), Some(8_000), None),
        None,
        "the same band: no change"
    );
    assert_eq!(
        rate.set_band(Some(3_000), None, None),
        Some(3_000),
        "a higher floor lifts the bitrate"
    );
    assert_eq!(
        rate.set_band(None, Some(1_000), None),
        Some(1_000),
        "a ceiling under the floor wins"
    );
    assert_eq!(rate.floor_kbps(), 1_000);
}

#[test]
fn with_a_band_a_cut_goes_to_what_arrived() {
    let mut rate = RateController::new(12_000);
    rate.set_band(Some(1_000), Some(12_000), Some(8_000));
    let mut cuts = Vec::new();
    for (r, now) in over_link(8, 10 * SECOND, 20_000, 20_000, 3_000) {
        if let Some(k) = rate.receive(&r, now, false).kbps {
            cuts.push(k);
        }
    }
    assert_eq!(
        cuts,
        vec![2_550],
        "85% of the 3 Mbit/s that arrived, in one step"
    );
}

#[test]
fn without_a_band_a_cut_is_thirty_percent_as_before() {
    let mut rate = RateController::new(12_000);
    let mut cuts = Vec::new();
    for (r, now) in over_link(8, 10 * SECOND, 20_000, 20_000, 3_000) {
        if let Some(k) = rate.receive(&r, now, false).kbps {
            cuts.push(k);
        }
    }
    assert_eq!(
        cuts,
        vec![2_800],
        "an app before tiers: 30% of the 4 Mbit/s start"
    );
}

#[test]
fn with_a_band_but_too_few_reports_a_cut_is_thirty_percent() {
    let mut rate = RateController::new(12_000);
    rate.set_band(Some(1_000), Some(12_000), Some(8_000));
    let now = 10 * SECOND;
    rate.receive(&plain(now, 0), now, false);
    assert_eq!(
        rate.receive(&plain(now + 20_000, 200), now + 20_000, false)
            .kbps,
        Some(5_600),
        "two reports say nothing of the link"
    );
}

#[test]
fn a_bands_cut_stops_at_its_floor() {
    let mut rate = RateController::new(12_000);
    rate.set_band(Some(4_000), Some(12_000), Some(8_000));
    for (r, now) in over_link(8, 10 * SECOND, 20_000, 20_000, 3_000) {
        rate.receive(&r, now, false);
    }
    assert_eq!(
        rate.kbps(),
        4_000,
        "the client moves to a lower tier from here"
    );
}

#[test]
fn with_a_band_the_first_seconds_raise_faster() {
    let mut rate = RateController::new(12_000);
    rate.set_band(Some(1_000), Some(12_000), Some(2_000));
    let mut now = 10 * SECOND;
    let mut raises = Vec::new();
    for _ in 0..270 {
        now += SECOND / 60;
        if let Some(k) = rate.receive(&plain(now, 5), now, false).kbps {
            raises.push(k);
        }
    }
    assert_eq!(
        raises,
        vec![2_500, 3_125, 3_907, 4_884],
        "+25% each calm second"
    );
}

#[test]
fn slow_start_ends_with_the_first_cut() {
    let mut rate = RateController::new(12_000);
    rate.set_band(Some(1_000), Some(12_000), Some(2_000));
    let mut now = 10 * SECOND;
    rate.receive(&plain(now, 0), now, false);
    now += 10_000;
    assert_eq!(rate.receive(&plain(now, 200), now, false).kbps, Some(1_400));
    let mut raises = Vec::new();
    for _ in 0..(3 * 60) {
        now += SECOND / 60;
        if let Some(k) = rate.receive(&plain(now, 5), now, false).kbps {
            raises.push(k);
        }
    }
    assert_eq!(raises, vec![1_540], "back to +10% after 2 calm seconds");
}

#[test]
fn slow_start_ends_after_ten_seconds() {
    let mut rate = RateController::new(50_000);
    rate.set_band(Some(200), Some(50_000), Some(200));
    let mut now = 10 * SECOND;
    let mut raises = Vec::new();
    for _ in 0..(16 * 60) {
        now += SECOND / 60;
        if rate.receive(&plain(now, 5), now, false).kbps.is_some() {
            raises.push(now);
        }
    }
    let gaps: Vec<u64> = raises.windows(2).map(|w| w[1] - w[0]).collect();
    assert_eq!(raises.len(), 12, "{raises:?}");
    assert!(gaps[..8].iter().all(|g| *g < 1_100_000), "{gaps:?}");
    assert!(
        gaps[gaps.len() - 3..].iter().all(|g| *g >= 2_000_000),
        "{gaps:?}"
    );
}

#[test]
fn a_new_path_starts_the_delay_floor_over() {
    let mut moved = RateController::new(12_000);
    let mut stayed = RateController::new(12_000);
    let mut now = 10 * SECOND;
    moved.receive(&plain(now, 0), now, false);
    stayed.receive(&plain(now, 0), now, false);
    moved.path_changed();
    now += 20_000;
    assert_eq!(
        moved.receive(&plain(now, 200), now, false).kbps,
        None,
        "the new path's own delay is its floor"
    );
    assert_eq!(
        stayed.receive(&plain(now, 200), now, false).kbps,
        Some(2_800),
        "without it: read as queueing"
    );
}

#[test]
fn extreme_timestamps_and_backward_clocks_do_not_trap_or_evict_the_baseline() {
    let t0 = 10 * SECOND;
    let min_delay = Report {
        last_frame: 1,
        capture_micros: (i64::MAX as u64) + 1,
        arrival_micros: 0,
        bytes_since_last: 0,
        flags: 0,
    };
    let max_delay = Report {
        last_frame: 2,
        capture_micros: 0,
        arrival_micros: i64::MAX as u64,
        bytes_since_last: 0,
        flags: 0,
    };

    let mut rate = RateController::new(12_000);
    rate.receive(&min_delay, t0, false);
    assert_eq!(rate.last_queue_micros(), Some(0));
    assert_eq!(
        rate.queueing_of(&max_delay),
        Some(i64::MAX),
        "delay - floor overflows: saturates"
    );
    let congested = rate.receive(&max_delay, t0 + 10_000, false);
    assert_eq!(rate.last_queue_micros(), Some(i64::MAX));
    assert!(congested.skipping);
    assert!(congested.kbps.is_some());

    let mut high_floor = RateController::new(12_000);
    high_floor.receive(&max_delay, t0, false);
    assert_eq!(
        high_floor.queueing_of(&min_delay),
        Some(i64::MIN),
        "the other sign saturates the other way"
    );

    let mut backward = RateController::new(12_000);
    backward.receive(&plain(t0, 0), t0, false);
    let first_cut = backward.receive(&plain(t0 + 20_000, 600), t0 + 20_000, false);
    assert_eq!(first_cut.kbps, Some(2_800));
    assert!(first_cut.skipping);
    assert!(backward.admit(t0 + 20_000));
    assert!(
        !backward.admit(t0 + 10_000),
        "a backward now does not bypass the 250 ms probe throttle"
    );
    let held = backward.receive(&plain(t0 + 15_000, 200), t0 - 1_000, false);
    assert_eq!(held.kbps, None, "a backward now does not wrap the cut hold");
    assert_eq!(
        backward.last_queue_micros(),
        Some(200_000),
        "nor evict the baseline floor"
    );

    let mut calm = RateController::new(12_000);
    calm.set_band(Some(1_000), Some(12_000), Some(2_000));
    calm.receive(&plain(t0, 0), t0, false);
    assert_eq!(
        calm.receive(&plain(t0, 0), t0 - 1_000, false).kbps,
        None,
        "no raise from a wrapped calm stretch"
    );
    assert_eq!(
        calm.receive(&plain(t0 + SECOND, 0), t0 + SECOND, false)
            .kbps,
        Some(2_500),
        "slow start survives a backward clock step"
    );
}

#[test]
fn huge_delivered_bytes_do_not_overflow() {
    let mut rate = RateController::new(12_000);
    rate.set_band(Some(1_000), Some(12_000), Some(8_000));
    let start = 10 * SECOND;
    for i in 0..6u64 {
        let now = start + i * 50_000;
        let r = Report {
            last_frame: (i + 1) as u32,
            capture_micros: start,
            arrival_micros: start + i * 50_000 + if i == 5 { 300_000 } else { 0 },
            bytes_since_last: u32::MAX,
            flags: 0,
        };
        rate.receive(&r, now, false);
    }
    assert!(rate.delivered_kbps().is_some());
    assert_eq!(rate.kbps(), 6_800, "min(kbps, delivered) * 85 / 100");
}
