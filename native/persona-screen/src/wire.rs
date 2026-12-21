//! The live-screen video wire (spec/fixtures/screen-video): message framing, a streaming parser, and the bodies the
//! helper and its clients exchange. Pure bytes: no capture, no sockets.
//!
//! Each message is a u32 big-endian length (the type byte plus the body), a u8 type, then the body. The node and the
//! hub relay these bytes without parsing them, so either side may add types the other skips by length.

use serde::{Deserialize, Serialize};

/// The protocol version the helper speaks, sent in hello and reported as screen_video.version.
pub const PROTOCOL_VERSION: i64 = 1;

/// A declared length over this closes the stream.
pub const MAX_MESSAGE_BYTES: usize = 4 * 1024 * 1024;

pub const KIND_HELLO: u8 = 1;
pub const KIND_FORMAT: u8 = 2;
pub const KIND_FRAME: u8 = 3;
pub const KIND_HEARTBEAT: u8 = 4;
pub const KIND_PAUSED: u8 = 5;
pub const KIND_RESUMED: u8 = 6;
pub const KIND_TIMING: u8 = 7;
pub const KIND_ENCODING: u8 = 8;
pub const KIND_START: u8 = 16;
pub const KIND_REPORT: u8 = 17;
pub const KIND_KEYFRAME: u8 = 18;
pub const KIND_UPDATE: u8 = 19;

/// frame flags.
pub const FLAG_KEYFRAME: u8 = 1;
pub const FLAG_REFINEMENT: u8 = 2;

/// report flags.
pub const FLAG_DECODING_ERROR: u8 = 1;

/// What can go wrong decoding the wire.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum WireError {
    /// A length prefix was below 1 or above MAX_MESSAGE_BYTES.
    MessageTooLong(usize),
    /// A body ended before a field it promised.
    Truncated,
    /// A control body was not the JSON its type requires.
    BadJson,
}

/// One framed message as it comes off the wire, before its body is decoded.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RawMessage {
    pub kind: u8,
    pub body: Vec<u8>,
}

/// Frames one message: a u32 length prefix, the type byte, then the body.
pub fn frame(kind: u8, body: &[u8]) -> Vec<u8> {
    let length = (1 + body.len()) as u32;
    let mut out = Vec::with_capacity(5 + body.len());
    out.extend_from_slice(&length.to_be_bytes());
    out.push(kind);
    out.extend_from_slice(body);
    out
}

/// Buffers stream bytes and yields whole messages as they complete. A length over MAX_MESSAGE_BYTES is an error, so a
/// confused or hostile peer cannot make the helper allocate without bound.
#[derive(Debug, Default)]
pub struct Parser {
    buffer: Vec<u8>,
}

impl Parser {
    pub fn new() -> Self {
        Self::default()
    }

    /// Bytes of a message that has not come whole yet.
    pub fn pending(&self) -> usize {
        self.buffer.len()
    }

    /// Appends bytes and returns every message that is now complete.
    pub fn push(&mut self, bytes: &[u8]) -> Result<Vec<RawMessage>, WireError> {
        self.buffer.extend_from_slice(bytes);
        let mut out = Vec::new();
        let mut i = 0usize;
        while self.buffer.len() - i >= 4 {
            let length = u32::from_be_bytes([
                self.buffer[i],
                self.buffer[i + 1],
                self.buffer[i + 2],
                self.buffer[i + 3],
            ]) as usize;
            if !(1..=MAX_MESSAGE_BYTES).contains(&length) {
                return Err(WireError::MessageTooLong(length));
            }
            if self.buffer.len() - i - 4 < length {
                break;
            }
            let kind = self.buffer[i + 4];
            let body = self.buffer[i + 5..i + 4 + length].to_vec();
            out.push(RawMessage { kind, body });
            i += 4 + length;
        }
        if i > 0 {
            self.buffer.drain(..i);
        }
        Ok(out)
    }
}

/// hello (helper -> client): the first message after the client's start.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Hello {
    pub version: i64,
    pub codec: String,
    pub display: i64,
    pub width: i64,
    pub height: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub rect: Option<Vec<i64>>,
    /// What this helper can do beyond the version's messages: "tiers" makes the phone offer Quality.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub features: Option<Vec<String>>,
    /// The display's size in points and in pixels, [width, height], so a client can work out each scale.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub points: Option<Vec<i64>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pixels: Option<Vec<i64>>,
    /// What encodes the stream: "hardware" on Windows.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub encoder: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub fallback: Option<String>,
}

/// The route a stream takes, as a client names it. Strings, so the helper never fails an update over a route kind it
/// does not know.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub struct Path {
    pub kind: String,
    pub via: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub min_rtt_ms: Option<f64>,
}

/// start (client -> helper): opens capture. display none means the main display.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub struct Start {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub display: Option<i64>,
    pub max_size: i64,
    pub fps: i64,
    pub max_kbps: i64,
    pub codecs: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scale: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub min_kbps: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub target_kbps: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub path: Option<Path>,
}

impl Start {
    /// The client set a bitrate band (quality tiers).
    pub fn tiered(&self) -> bool {
        self.min_kbps.is_some()
    }
}

/// update (client -> helper): any of start's fields again, plus paused and path.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub struct Update {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub display: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_size: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub fps: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_kbps: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub codecs: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub paused: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scale: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub min_kbps: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub target_kbps: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub path: Option<Path>,
}

/// paused (helper -> client): capture stopped; the client goes back to RFB.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Paused {
    pub reason: String,
}

/// heartbeat (helper -> client): sent once a second while no frame went out.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Heartbeat {
    pub last: i64,
}

/// timing (helper -> client): once a second while frames go out, the helper's side of the latency the connection
/// stats break down, as medians in milliseconds, and what went out.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub struct Timing {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub capture_ms: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub encode_ms: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub network_ms: Option<f64>,
    pub kbps: i64,
    pub fps: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub target_kbps: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub skipped: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub blocked_ms: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pending: Option<i64>,
}

/// encoding (helper -> client): what the encoder runs at now, sent after hello and again after each change.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub struct Encoding {
    pub width: i64,
    pub height: i64,
    pub fps: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scale: Option<f64>,
    pub min_kbps: i64,
    pub max_kbps: i64,
}

/// format (helper -> client): the codec's parameter sets (HEVC VPS/SPS/PPS, or H.264 SPS/PPS).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Format {
    pub parameter_sets: Vec<Vec<u8>>,
}

/// frame (helper -> client): one encoded sample as length-prefixed NAL units (AVCC).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Frame {
    pub number: u32,
    pub capture_micros: u64,
    pub flags: u8,
    pub sample: Vec<u8>,
}

impl Frame {
    pub fn keyframe(&self) -> bool {
        self.flags & FLAG_KEYFRAME != 0
    }

    pub fn refinement(&self) -> bool {
        self.flags & FLAG_REFINEMENT != 0
    }
}

/// report (client -> helper): how the latest frame arrived, driving bandwidth adaptation.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Report {
    pub last_frame: u32,
    pub capture_micros: u64,
    pub arrival_micros: u64,
    pub bytes_since_last: u32,
    pub flags: u8,
}

impl Report {
    pub fn decoding_error(&self) -> bool {
        self.flags & FLAG_DECODING_ERROR != 0
    }
}

/// One decoded message in either direction. Unknown keeps a type neither side understands, so it is skipped by length.
#[derive(Debug, Clone, PartialEq)]
pub enum Message {
    Hello(Hello),
    Format(Format),
    Frame(Frame),
    Heartbeat(Heartbeat),
    Paused(Paused),
    Resumed,
    Timing(Timing),
    Encoding(Encoding),
    Start(Start),
    Report(Report),
    Keyframe,
    Update(Update),
    Unknown { kind: u8, body: Vec<u8> },
}

impl Message {
    /// The whole on-the-wire message, length prefix and all.
    pub fn framed(&self) -> Vec<u8> {
        match self {
            Message::Hello(m) => frame(KIND_HELLO, &encode_json(m)),
            Message::Format(m) => frame(KIND_FORMAT, &encode_format(m)),
            Message::Frame(m) => frame(KIND_FRAME, &encode_frame(m)),
            Message::Heartbeat(m) => frame(KIND_HEARTBEAT, &encode_json(m)),
            Message::Paused(m) => frame(KIND_PAUSED, &encode_json(m)),
            Message::Resumed => frame(KIND_RESUMED, b"{}"),
            Message::Timing(m) => frame(KIND_TIMING, &encode_json(m)),
            Message::Encoding(m) => frame(KIND_ENCODING, &encode_json(m)),
            Message::Start(m) => frame(KIND_START, &encode_json(m)),
            Message::Report(m) => frame(KIND_REPORT, &encode_report(m)),
            Message::Keyframe => frame(KIND_KEYFRAME, &[]),
            Message::Update(m) => frame(KIND_UPDATE, &encode_json(m)),
            Message::Unknown { kind, body } => frame(*kind, body),
        }
    }

    /// Decodes a framed message's type and body. An unrecognised type becomes Unknown.
    pub fn decode(kind: u8, body: &[u8]) -> Result<Message, WireError> {
        match kind {
            KIND_HELLO => Ok(Message::Hello(decode_json(body)?)),
            KIND_FORMAT => Ok(Message::Format(decode_format(body)?)),
            KIND_FRAME => Ok(Message::Frame(decode_frame(body)?)),
            KIND_HEARTBEAT => Ok(Message::Heartbeat(decode_json(body)?)),
            KIND_PAUSED => Ok(Message::Paused(decode_json(body)?)),
            KIND_RESUMED => Ok(Message::Resumed),
            KIND_TIMING => Ok(Message::Timing(decode_json(body)?)),
            KIND_ENCODING => Ok(Message::Encoding(decode_json(body)?)),
            KIND_START => Ok(Message::Start(decode_json(body)?)),
            KIND_REPORT => Ok(Message::Report(decode_report(body)?)),
            KIND_KEYFRAME => Ok(Message::Keyframe),
            KIND_UPDATE => Ok(Message::Update(decode_json(body)?)),
            other => Ok(Message::Unknown {
                kind: other,
                body: body.to_vec(),
            }),
        }
    }
}

fn encode_json<T: Serialize>(value: &T) -> Vec<u8> {
    // The wire has no JSON a plain struct can fail to encode; a failure here would be a programming error.
    serde_json::to_vec(value).unwrap_or_else(|_| b"{}".to_vec())
}

fn decode_json<T: for<'de> Deserialize<'de>>(body: &[u8]) -> Result<T, WireError> {
    serde_json::from_slice(body).map_err(|_| WireError::BadJson)
}

fn encode_format(m: &Format) -> Vec<u8> {
    let mut out = Vec::new();
    out.push(m.parameter_sets.len() as u8);
    for set in &m.parameter_sets {
        out.extend_from_slice(&(set.len() as u16).to_be_bytes());
        out.extend_from_slice(set);
    }
    out
}

fn decode_format(body: &[u8]) -> Result<Format, WireError> {
    let mut r = Reader::new(body);
    let count = r.u8()?;
    let mut sets = Vec::with_capacity(count as usize);
    for _ in 0..count {
        let length = r.u16()? as usize;
        sets.push(r.take(length)?.to_vec());
    }
    Ok(Format {
        parameter_sets: sets,
    })
}

fn encode_frame(m: &Frame) -> Vec<u8> {
    let mut out = Vec::with_capacity(13 + m.sample.len());
    out.extend_from_slice(&m.number.to_be_bytes());
    out.extend_from_slice(&m.capture_micros.to_be_bytes());
    out.push(m.flags);
    out.extend_from_slice(&m.sample);
    out
}

fn decode_frame(body: &[u8]) -> Result<Frame, WireError> {
    let mut r = Reader::new(body);
    let number = r.u32()?;
    let capture_micros = r.u64()?;
    let flags = r.u8()?;
    Ok(Frame {
        number,
        capture_micros,
        flags,
        sample: r.rest().to_vec(),
    })
}

fn encode_report(m: &Report) -> Vec<u8> {
    let mut out = Vec::with_capacity(25);
    out.extend_from_slice(&m.last_frame.to_be_bytes());
    out.extend_from_slice(&m.capture_micros.to_be_bytes());
    out.extend_from_slice(&m.arrival_micros.to_be_bytes());
    out.extend_from_slice(&m.bytes_since_last.to_be_bytes());
    out.push(m.flags);
    out
}

fn decode_report(body: &[u8]) -> Result<Report, WireError> {
    let mut r = Reader::new(body);
    let last_frame = r.u32()?;
    let capture_micros = r.u64()?;
    let arrival_micros = r.u64()?;
    let bytes_since_last = r.u32()?;
    let flags = r.u8()?;
    Ok(Report {
        last_frame,
        capture_micros,
        arrival_micros,
        bytes_since_last,
        flags,
    })
}

/// Fixed-width big-endian fields from a message body, bounds-checked.
struct Reader<'a> {
    bytes: &'a [u8],
    i: usize,
}

impl<'a> Reader<'a> {
    fn new(bytes: &'a [u8]) -> Self {
        Self { bytes, i: 0 }
    }

    fn remaining(&self) -> usize {
        self.bytes.len() - self.i
    }

    fn u8(&mut self) -> Result<u8, WireError> {
        if self.remaining() < 1 {
            return Err(WireError::Truncated);
        }
        let v = self.bytes[self.i];
        self.i += 1;
        Ok(v)
    }

    fn u16(&mut self) -> Result<u16, WireError> {
        Ok(u16::from_be_bytes(self.fixed::<2>()?))
    }

    fn u32(&mut self) -> Result<u32, WireError> {
        Ok(u32::from_be_bytes(self.fixed::<4>()?))
    }

    fn u64(&mut self) -> Result<u64, WireError> {
        Ok(u64::from_be_bytes(self.fixed::<8>()?))
    }

    fn fixed<const N: usize>(&mut self) -> Result<[u8; N], WireError> {
        if self.remaining() < N {
            return Err(WireError::Truncated);
        }
        let mut out = [0u8; N];
        out.copy_from_slice(&self.bytes[self.i..self.i + N]);
        self.i += N;
        Ok(out)
    }

    fn take(&mut self, n: usize) -> Result<&'a [u8], WireError> {
        if self.remaining() < n {
            return Err(WireError::Truncated);
        }
        let out = &self.bytes[self.i..self.i + n];
        self.i += n;
        Ok(out)
    }

    fn rest(&mut self) -> &'a [u8] {
        let out = &self.bytes[self.i..];
        self.i = self.bytes.len();
        out
    }
}
