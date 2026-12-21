//! Annex B to AVCC: Media Foundation hands the helper start codes, the wire carries length-prefixed NAL units.

use persona_screen::annexb;

#[test]
fn splits_on_three_and_four_byte_start_codes() {
    let stream = [
        0, 0, 0, 1, 0x67, 0x64, 0x00, // SPS
        0, 0, 0, 1, 0x68, 0xee, // PPS
        0, 0, 1, 0x65, 0xaa, 0xbb, // IDR
        0, 0, 1, 0x41, 0xcc, // slice
    ];
    let nals = annexb::split(&stream);
    assert_eq!(
        nals,
        vec![
            vec![0x67, 0x64, 0x00],
            vec![0x68, 0xee],
            vec![0x65, 0xaa, 0xbb],
            vec![0x41, 0xcc]
        ]
    );
    assert_eq!(
        annexb::parameter_sets(&nals, false),
        vec![vec![0x67, 0x64, 0x00], vec![0x68, 0xee]]
    );
}

#[test]
fn rewrites_as_length_prefixed_units_and_drops_aud_and_sei() {
    let stream = [
        0, 0, 0, 1, 0x09, 0x10, // AUD: dropped
        0, 0, 0, 1, 0x06, 0x05, 0x01, // SEI: dropped
        0, 0, 0, 1, 0x67, 0x64, // SPS
        0, 0, 0, 1, 0x65, 0xaa, 0xbb, // IDR
    ];
    assert_eq!(
        annexb::to_avcc(&stream, false),
        vec![0, 0, 0, 2, 0x67, 0x64, 0, 0, 0, 3, 0x65, 0xaa, 0xbb]
    );
}

#[test]
fn hevc_types() {
    // HEVC: the type is bits 1..=6 of the first byte. 32/33/34 are VPS/SPS/PPS, 35 AUD, 39/40 SEI.
    let vps = [32 << 1, 0x01];
    let sps = [33 << 1, 0x01];
    let pps = [34 << 1, 0x01];
    let aud = [35 << 1, 0x01];
    let sei = [39 << 1, 0x01];
    assert_eq!(annexb::hevc_type(&vps), 32);
    assert_eq!(
        annexb::parameter_sets(
            &[vps.to_vec(), sps.to_vec(), pps.to_vec(), aud.to_vec()],
            true
        )
        .len(),
        3
    );
    assert!(annexb::is_dropped(&aud, true));
    assert!(annexb::is_dropped(&sei, true));
    assert!(!annexb::is_dropped(&vps, true));
}

#[test]
fn a_frame_sample_drops_the_parameter_sets_and_marks_idr_frames() {
    let nals = vec![
        vec![0x67, 0x64],
        vec![0x68, 0xee],
        vec![0x65, 0xaa],
        vec![0x41, 0xbb],
    ];
    assert_eq!(
        annexb::frame_sample(&nals, false),
        vec![0, 0, 0, 2, 0x65, 0xaa, 0, 0, 0, 2, 0x41, 0xbb]
    );
    assert!(annexb::has_idr(&nals, false));
    assert!(!annexb::has_idr(&nals[3..], false));
}

#[test]
fn an_empty_or_start_code_only_stream_is_nothing() {
    assert!(annexb::split(&[]).is_empty());
    assert!(annexb::split(&[0, 0, 0, 1]).is_empty());
    assert!(annexb::to_avcc(&[0, 0, 1], false).is_empty());
}
