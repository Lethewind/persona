//! The encoder backends: the portable trait the session drives, a fake encoder for tests and for --fake, and (on
//! Windows) the Media Foundation hardware encoder in mf.rs.

use crate::capture::Frame;

#[cfg(windows)]
pub mod mf;

/// What the encoder runs at. A size change means a new encoder (the hardware ones cannot resize), so the session
/// configures again and sends a fresh format and keyframe.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EncoderConfig {
    /// "hevc" or "h264".
    pub codec: String,
    pub width: u32,
    pub height: u32,
    pub fps: u32,
    pub kbps: i64,
}

/// Per-picture options.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct EncodeOptions {
    /// Encode this picture as a keyframe.
    pub force_keyframe: bool,
    /// Encode at this bitrate for this picture only (an idle refinement pass); none: the configured one.
    pub kbps: Option<i64>,
}

/// One encoded picture: the sample as length-prefixed NAL units, and the parameter sets when they are known.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Encoded {
    pub keyframe: bool,
    pub sample: Vec<u8>,
    pub parameter_sets: Vec<Vec<u8>>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum EncodeError {
    /// This encoder cannot encode that codec or size.
    Unsupported(String),
    Failed(String),
}

pub trait Encoder: Send {
    /// (Re)configures the encoder. A size or codec change is a new encoder.
    fn configure(&mut self, config: &EncoderConfig) -> Result<(), EncodeError>;

    /// Changes the target bitrate of the running encoder.
    fn set_bitrate(&mut self, kbps: i64) -> Result<(), EncodeError>;

    /// Encodes one picture.
    fn encode(&mut self, frame: &Frame, options: &EncodeOptions) -> Result<Encoded, EncodeError>;

    /// The codecs this encoder can encode, best first.
    fn codecs(&self) -> Vec<String>;

    /// Releases the encoder.
    fn close(&mut self);
}

/// An encoder that makes samples up: a header the tests can read, parameter sets per codec, and a keyframe on the
/// first picture and every "keyframe_every" after it.
pub struct FakeEncoder {
    codecs: Vec<String>,
    config: Option<EncoderConfig>,
    bitrates: Vec<i64>,
    frames: u64,
    pub keyframe_every: u64,
    /// Fail the next configure() (the session then tries H.264, or pauses).
    pub fail_configure: bool,
}

impl Default for FakeEncoder {
    fn default() -> Self {
        Self::new(vec!["hevc".to_string(), "h264".to_string()])
    }
}

impl FakeEncoder {
    pub fn new(codecs: Vec<String>) -> Self {
        Self {
            codecs,
            config: None,
            bitrates: Vec::new(),
            frames: 0,
            keyframe_every: 600,
            fail_configure: false,
        }
    }

    /// Every bitrate set_bitrate() was asked for, in order.
    pub fn bitrates(&self) -> &[i64] {
        &self.bitrates
    }

    pub fn frames(&self) -> u64 {
        self.frames
    }

    /// The picture number a fake sample carries (see sample()).
    pub fn sample_number(sample: &[u8]) -> Option<u32> {
        if sample.len() < 9 || &sample[..4] != b"FAKE" {
            return None;
        }
        Some(u32::from_be_bytes([
            sample[4], sample[5], sample[6], sample[7],
        ]))
    }

    /// Whether a fake sample says it is a keyframe.
    pub fn sample_keyframe(sample: &[u8]) -> Option<bool> {
        if sample.len() < 9 || &sample[..4] != b"FAKE" {
            return None;
        }
        Some(sample[8] != 0)
    }
}

impl Encoder for FakeEncoder {
    fn configure(&mut self, config: &EncoderConfig) -> Result<(), EncodeError> {
        if self.fail_configure {
            return Err(EncodeError::Unsupported(config.codec.clone()));
        }
        if !self.codecs.iter().any(|c| c == &config.codec) {
            return Err(EncodeError::Unsupported(config.codec.clone()));
        }
        self.config = Some(config.clone());
        self.frames = 0;
        Ok(())
    }

    fn set_bitrate(&mut self, kbps: i64) -> Result<(), EncodeError> {
        self.bitrates.push(kbps);
        if let Some(config) = self.config.as_mut() {
            config.kbps = kbps;
        }
        Ok(())
    }

    fn encode(&mut self, _frame: &Frame, options: &EncodeOptions) -> Result<Encoded, EncodeError> {
        let config = self
            .config
            .clone()
            .ok_or_else(|| EncodeError::Failed("not configured".to_string()))?;
        self.frames += 1;
        let keyframe =
            options.force_keyframe || (self.frames - 1) % self.keyframe_every.max(1) == 0;
        let kbps = options.kbps.unwrap_or(config.kbps);
        let mut sample = Vec::with_capacity(18);
        sample.extend_from_slice(b"FAKE");
        sample.extend_from_slice(&(self.frames as u32).to_be_bytes());
        sample.push(u8::from(keyframe));
        sample.extend_from_slice(&(config.width as u16).to_be_bytes());
        sample.extend_from_slice(&(config.height as u16).to_be_bytes());
        sample.extend_from_slice(&(kbps as u32).to_be_bytes());
        let (w, h) = (config.width as u16, config.height as u16);
        let size = |prefix: &[u8]| {
            let mut set = prefix.to_vec();
            set.extend_from_slice(&w.to_be_bytes());
            set.extend_from_slice(&h.to_be_bytes());
            set
        };
        let parameter_sets = if config.codec == "hevc" {
            vec![
                vec![0x40, 0x01, 0x0c],
                size(&[0x42, 0x01, 0x01]),
                vec![0x44, 0x01, 0xc1],
            ]
        } else {
            vec![size(&[0x67, 0x64, 0x00]), vec![0x68, 0xee, 0x3c, 0x80]]
        };
        Ok(Encoded {
            keyframe,
            sample,
            parameter_sets,
        })
    }

    fn codecs(&self) -> Vec<String> {
        self.codecs.clone()
    }

    fn close(&mut self) {
        self.config = None;
    }
}
