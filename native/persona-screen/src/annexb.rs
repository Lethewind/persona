//! H.264 / HEVC byte-stream helpers. Media Foundation hands the helper an Annex B stream (start codes); the video wire
//! carries length-prefixed NAL units (AVCC), and the parameter sets travel in their own format message.

/// Splits an Annex B stream into NAL units (their bytes without the start code).
pub fn split(stream: &[u8]) -> Vec<Vec<u8>> {
    let mut out = Vec::new();
    let mut start: Option<usize> = None;
    let mut i = 0usize;
    while i < stream.len() {
        let code_len = start_code_len(stream, i);
        if code_len > 0 {
            if let Some(s) = start {
                if s < i {
                    out.push(stream[s..i].to_vec());
                }
            }
            i += code_len;
            start = Some(i);
            continue;
        }
        i += 1;
    }
    if let Some(s) = start {
        if s < stream.len() {
            out.push(stream[s..].to_vec());
        }
    }
    out
}

fn start_code_len(stream: &[u8], i: usize) -> usize {
    if i + 3 <= stream.len() && stream[i..i + 3] == [0, 0, 1] {
        return 3;
    }
    if i + 4 <= stream.len() && stream[i..i + 4] == [0, 0, 0, 1] {
        return 4;
    }
    0
}

/// The NAL unit type of an H.264 unit (the first byte's low five bits).
pub fn h264_type(nal: &[u8]) -> u8 {
    nal.first().map(|b| b & 0x1f).unwrap_or(0)
}

/// The NAL unit type of an HEVC unit (the first byte's bits 1..=6).
pub fn hevc_type(nal: &[u8]) -> u8 {
    nal.first().map(|b| (b >> 1) & 0x3f).unwrap_or(0)
}

/// Whether a unit is an access unit delimiter or a filler/SEI the wire does not carry: the Mac's x264 path drops both,
/// and a decoder fed a sample without them behaves the same.
pub fn is_dropped(nal: &[u8], hevc: bool) -> bool {
    if hevc {
        matches!(hevc_type(nal), 35 | 39 | 40)
    } else {
        matches!(h264_type(nal), 6 | 9 | 12)
    }
}

fn is_parameter_set(nal: &[u8], hevc: bool) -> bool {
    if hevc {
        matches!(hevc_type(nal), 32..=34)
    } else {
        matches!(h264_type(nal), 7 | 8)
    }
}

/// The parameter sets of a stream (H.264 SPS/PPS, HEVC VPS/SPS/PPS), in the order the wire carries them.
pub fn parameter_sets(nals: &[Vec<u8>], hevc: bool) -> Vec<Vec<u8>> {
    nals.iter()
        .filter(|n| is_parameter_set(n, hevc))
        .cloned()
        .collect()
}

/// Whether any unit of a frame is an IDR picture: the frame is a keyframe.
pub fn has_idr(nals: &[Vec<u8>], hevc: bool) -> bool {
    nals.iter().any(|n| {
        if hevc {
            matches!(hevc_type(n), 16..=21)
        } else {
            h264_type(n) == 5
        }
    })
}

/// The length-prefixed sample for one frame: the NAL units without the ones is_dropped() names and without the
/// parameter sets, which travel in the format message.
pub fn frame_sample(nals: &[Vec<u8>], hevc: bool) -> Vec<u8> {
    let mut out = Vec::new();
    for nal in nals {
        if nal.is_empty() || is_dropped(nal, hevc) || is_parameter_set(nal, hevc) {
            continue;
        }
        out.extend_from_slice(&(nal.len() as u32).to_be_bytes());
        out.extend_from_slice(nal);
    }
    out
}

/// Rewrites an Annex B stream as length-prefixed NAL units, dropping the units is_dropped() names.
pub fn to_avcc(stream: &[u8], hevc: bool) -> Vec<u8> {
    let mut out = Vec::with_capacity(stream.len());
    for nal in split(stream) {
        if nal.is_empty() || is_dropped(&nal, hevc) {
            continue;
        }
        out.extend_from_slice(&(nal.len() as u32).to_be_bytes());
        out.extend_from_slice(&nal);
    }
    out
}
