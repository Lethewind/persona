//! How the helper was launched. The node starts it with a loopback address and a one-time token; the helper connects,
//! says the token as its first line, then carries the framed stream. --preflight answers what the node reports as
//! screen_video.permission and screen_video.codecs without opening a stream.

use std::fmt;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Endpoint {
    /// A loopback TCP address, host:port.
    Tcp(String),
    /// A Unix socket path (the Mac's way; kept so one node build can drive either helper).
    Unix(String),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Mode {
    /// Connect to the node, send the token as the first line, then carry the stream.
    Stream { endpoint: Endpoint, token: String },
    /// Print whether capture works and which codecs encode, then exit.
    Preflight,
    /// Print this machine's capture adapters and outputs and what duplicating them answers, then exit.
    Diagnose,
    /// Capture and encode for this many seconds, then print what happened (bench.rs).
    Bench { seconds: u64 },
    /// Print the helper's name, version and wire protocol version, then exit.
    Version,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Arguments {
    pub mode: Mode,
    /// The display to capture, or none for the main display (the start message may override it).
    pub display: Option<i64>,
    /// Use the synthetic capture and encoder: for tests and for driving the wire without a GPU.
    pub fake: bool,
    /// With --bench: offer only this codec ("hevc" or "h264") instead of the helper's preference order.
    pub codec: Option<String>,
    /// With --bench: capture one window with Windows.Graphics.Capture instead of a display, for a desktop that has no
    /// display attached.
    pub window: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ParseError {
    /// A flag that takes a value had none after it.
    MissingValue(String),
    /// A value did not parse (e.g. --display x).
    BadValue(String),
    /// Neither --preflight, --bench nor a --connect/--socket pair with --token was given.
    NoMode,
}

impl fmt::Display for ParseError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            ParseError::MissingValue(flag) => write!(f, "{flag} needs a value"),
            ParseError::BadValue(flag) => write!(f, "{flag} has a bad value"),
            ParseError::NoMode => {
                write!(f, "neither --preflight nor --connect/--socket with --token")
            }
        }
    }
}

/// Parses the arguments after the program name. Unknown flags are ignored, so an older node can pass newer switches.
pub fn parse(argv: &[String]) -> Result<Arguments, ParseError> {
    let mut connect: Option<String> = None;
    let mut socket: Option<String> = None;
    let mut token: Option<String> = None;
    let mut preflight = false;
    let mut diagnose = false;
    let mut version = false;
    let mut bench: Option<u64> = None;
    let mut codec: Option<String> = None;
    let mut window = false;
    let mut fake = false;
    let mut display: Option<i64> = None;

    let mut i = 0usize;
    while i < argv.len() {
        let arg = argv[i].as_str();
        let mut value = |flag: &str| -> Result<String, ParseError> {
            if i + 1 >= argv.len() {
                return Err(ParseError::MissingValue(flag.to_string()));
            }
            i += 1;
            Ok(argv[i].clone())
        };
        match arg {
            "--connect" => connect = Some(value("--connect")?),
            "--socket" => socket = Some(value("--socket")?),
            "--token" => token = Some(value("--token")?),
            "--display" => {
                let raw = value("--display")?;
                display = Some(
                    raw.parse::<i64>()
                        .map_err(|_| ParseError::BadValue("--display".to_string()))?,
                );
            }
            "--preflight" => preflight = true,
            "--diagnose" => diagnose = true,
            "version" => version = true,
            "--codec" => codec = Some(value("--codec")?),
            "--bench" => {
                let raw = value("--bench")?;
                bench = Some(
                    raw.parse::<u64>()
                        .map_err(|_| ParseError::BadValue("--bench".to_string()))?,
                );
            }
            "--fake" => fake = true,
            "--window" => window = true,
            _ => {}
        }
        i += 1;
    }

    if preflight {
        return Ok(Arguments {
            mode: Mode::Preflight,
            display,
            fake,
            codec,
            window,
        });
    }
    if diagnose {
        return Ok(Arguments {
            mode: Mode::Diagnose,
            display,
            fake,
            codec,
            window,
        });
    }
    if let Some(seconds) = bench {
        return Ok(Arguments {
            mode: Mode::Bench { seconds },
            display,
            fake,
            codec,
            window,
        });
    }
    if version && connect.is_none() && socket.is_none() {
        return Ok(Arguments {
            mode: Mode::Version,
            display,
            fake,
            codec,
            window,
        });
    }
    let endpoint = match (connect, socket) {
        (Some(addr), _) => Endpoint::Tcp(addr),
        (None, Some(path)) => Endpoint::Unix(path),
        _ => return Err(ParseError::NoMode),
    };
    match token {
        Some(token) => Ok(Arguments {
            mode: Mode::Stream { endpoint, token },
            display,
            fake,
            codec,
            window,
        }),
        None => Err(ParseError::NoMode),
    }
}
