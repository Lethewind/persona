//! The capture backends: the portable trait the session drives, a synthetic source for tests and for --fake, and (on
//! Windows) DXGI desktop duplication, Windows.Graphics.Capture and GDI in dxgi.rs, wgc.rs and gdi.rs.

use std::any::Any;
use std::time::{Duration, Instant};

use crate::plan;

#[cfg(windows)]
use windows::Win32::Foundation::HWND;

#[cfg(windows)]
pub mod convert;
#[cfg(windows)]
pub mod dxgi;
#[cfg(windows)]
pub mod gdi;
#[cfg(windows)]
pub mod wgc;

/// One display as a client sees it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DisplayInfo {
    pub id: i64,
    /// The display's size in points (what a client scales by) and in pixels.
    pub points: (i64, i64),
    pub pixels: (i64, i64),
    pub main: bool,
}

/// What the encoder is asked for: the capture backend hands over pictures at this size and rate.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CaptureConfig {
    pub width: u32,
    pub height: u32,
    pub fps: u32,
}

/// One captured picture. The payload is the backend's own: a DXGI texture on Windows, bytes for the synthetic source.
pub struct Frame {
    /// When the picture was captured, microseconds on the helper's monotonic clock.
    pub captured_micros: u64,
    pub payload: Box<dyn Any + Send>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum CaptureError {
    /// The process may not read the desktop (E_ACCESSDENIED): no permission.
    AccessDenied,
    /// The desktop is the secure one (a UAC prompt, the lock screen, Ctrl+Alt+Del): only a SYSTEM process may read it.
    SecureDesktop,
    /// The session is disconnected or at the login window.
    SessionDisconnected,
    /// The display went away (DXGI_ERROR_ACCESS_LOST after a mode change, or no such output).
    DisplayGone,
    Other(String),
}

impl CaptureError {
    /// The paused reason a client is told.
    pub fn reason(&self) -> &'static str {
        match self {
            CaptureError::AccessDenied => plan::PERMISSION,
            CaptureError::SecureDesktop => plan::LOCKED,
            CaptureError::SessionDisconnected => plan::LOGIN_WINDOW,
            CaptureError::DisplayGone => plan::DISPLAY_GONE,
            CaptureError::Other(_) => plan::BUSY,
        }
    }
}

pub trait Capture: Send {
    /// The displays this backend can capture. Asking may also be where a backend chooses how it captures (see
    /// WindowsCapture), so it takes &mut self.
    fn displays(&mut self) -> Result<Vec<DisplayInfo>, CaptureError>;

    /// Opens capture on a display. The backend scales and paces pictures to config.
    fn open(&mut self, display: i64, config: &CaptureConfig) -> Result<(), CaptureError>;

    /// Applies a new size or frame rate to the running capture.
    fn reconfigure(&mut self, config: &CaptureConfig) -> Result<(), CaptureError>;

    /// The next picture, or none when nothing changed before the timeout. An error is a reason to pause.
    fn next_frame(&mut self, timeout: Duration) -> Result<Option<Frame>, CaptureError>;

    /// Why the session stops capture now (a paused reason), or none while it can run.
    fn session_reason(&self) -> Option<String>;

    /// Stops capture and releases the backend's resources.
    fn close(&mut self);
}

/// A capture that makes pictures up: one 1920x1080 display, frames paced at the configured rate, and a screen that
/// goes still after "changing_frames" frames. It exists so the wire, the session and the node can be driven end to end
/// without a GPU.
pub struct SyntheticCapture {
    displays: Vec<DisplayInfo>,
    config: Option<CaptureConfig>,
    next_at: Option<Instant>,
    frames: u64,
    pub changing_frames: Option<u64>,
    pub session: Option<String>,
}

impl Default for SyntheticCapture {
    fn default() -> Self {
        Self::new()
    }
}

impl SyntheticCapture {
    pub fn new() -> Self {
        Self {
            displays: vec![DisplayInfo {
                id: 1,
                points: (1920, 1080),
                pixels: (1920, 1080),
                main: true,
            }],
            config: None,
            next_at: None,
            frames: 0,
            changing_frames: None,
            session: None,
        }
    }

    /// How many pictures it has made since it was opened.
    pub fn frames(&self) -> u64 {
        self.frames
    }
}

impl Capture for SyntheticCapture {
    fn displays(&mut self) -> Result<Vec<DisplayInfo>, CaptureError> {
        Ok(self.displays.clone())
    }

    fn open(&mut self, _display: i64, config: &CaptureConfig) -> Result<(), CaptureError> {
        self.config = Some(config.clone());
        self.next_at = Some(Instant::now());
        self.frames = 0;
        Ok(())
    }

    fn reconfigure(&mut self, config: &CaptureConfig) -> Result<(), CaptureError> {
        self.config = Some(config.clone());
        Ok(())
    }

    fn next_frame(&mut self, timeout: Duration) -> Result<Option<Frame>, CaptureError> {
        let Some(config) = self.config.clone() else {
            return Err(CaptureError::Other("not open".to_string()));
        };
        if let Some(reason) = &self.session {
            return Err(CaptureError::Other(format!("session stopped: {reason}")));
        }
        if let Some(limit) = self.changing_frames {
            if self.frames >= limit {
                return Ok(None);
            }
        }
        let Some(next_at) = self.next_at else {
            return Ok(None);
        };
        let now = Instant::now();
        if next_at > now {
            if next_at - now > timeout {
                return Ok(None);
            }
            std::thread::sleep(next_at - now);
        }
        let interval = Duration::from_nanos(1_000_000_000u64 / config.fps.max(1) as u64);
        self.next_at = Some(next_at + interval);
        self.frames += 1;
        let mut payload = Vec::with_capacity(16);
        payload.extend_from_slice(b"SYNTH");
        payload.extend_from_slice(&self.frames.to_be_bytes());
        payload.extend_from_slice(&config.width.to_be_bytes());
        payload.extend_from_slice(&config.height.to_be_bytes());
        Ok(Some(Frame {
            captured_micros: 0,
            payload: Box::new(payload),
        }))
    }

    fn session_reason(&self) -> Option<String> {
        self.session.clone()
    }

    fn close(&mut self) {
        self.config = None;
        self.next_at = None;
    }
}

/// The capture backend on Windows, in the order they are tried:
///
/// 1. DXGI desktop duplication, where the desktop has a DXGI output: no border, no consent, nothing on screen.
/// 2. Windows.Graphics.Capture, for a desktop on an indirect display (a virtual display driver), which has no DXGI
///    output: it captures the composition, with the cursor.
/// 3. GDI screen capture, the last resort (it reads black on a desktop that has no GDI surface).
///
/// Which one runs is decided by the first displays() call and remembered; the helper logs the choice on stderr.
#[cfg(windows)]
pub enum WindowsCapture {
    Dxgi(dxgi::DxgiCapture),
    Wgc(wgc::WgcCapture),
    Gdi(gdi::GdiCapture),
    /// Not chosen yet.
    Undecided,
}

#[cfg(windows)]
impl WindowsCapture {
    pub fn new() -> Result<Self, CaptureError> {
        Ok(Self::Undecided)
    }

    /// Capture one window with Windows.Graphics.Capture instead of a display: the --window diagnostics path, for a
    /// desktop with no display attached.
    pub fn window(window: HWND) -> Result<Self, CaptureError> {
        Ok(Self::Wgc(wgc::WgcCapture::for_window(window)?))
    }

    /// The first window that yields a capture item, with its label, or none.
    pub fn capturable_window() -> Option<(&'static str, HWND)> {
        wgc::winrt_init();
        wgc::candidate_windows()
            .into_iter()
            .find(|(_, window)| wgc::window_item(*window).is_ok())
    }

    /// Whether this session's desktop can be captured at all, by any backend: what --preflight reports.
    pub fn probe() -> bool {
        dxgi::DxgiCapture::probe() || wgc::probe() || gdi::probe()
    }

    /// What --diagnose prints: the DXGI walk, then what GDI and Windows.Graphics.Capture see.
    pub fn diagnose() -> Vec<String> {
        let mut lines = dxgi::DxgiCapture::diagnose();
        lines.extend(gdi::describe());
        lines.extend(wgc::describe());
        lines
    }

    /// The backend in use, once chosen.
    pub fn backend(&self) -> &'static str {
        match self {
            Self::Dxgi(_) => "dxgi",
            Self::Wgc(_) => "wgc",
            Self::Gdi(_) => "gdi",
            Self::Undecided => "undecided",
        }
    }

    fn choose(&mut self) -> Result<(), CaptureError> {
        if !matches!(self, Self::Undecided) {
            return Ok(());
        }
        if let Ok(mut dxgi) = dxgi::DxgiCapture::new() {
            if let Ok(displays) = dxgi.displays() {
                if !displays.is_empty() {
                    eprintln!("persona-screen: capture backend: dxgi (desktop duplication)");
                    *self = Self::Dxgi(dxgi);
                    return Ok(());
                }
            }
        }
        if wgc::probe() {
            let wgc = wgc::WgcCapture::new()?;
            eprintln!("persona-screen: capture backend: wgc (no DXGI output for this desktop)");
            *self = Self::Wgc(wgc);
            return Ok(());
        }
        let gdi = gdi::GdiCapture::new()?;
        eprintln!("persona-screen: capture backend: gdi (no DXGI output, and no capture item)");
        *self = Self::Gdi(gdi);
        Ok(())
    }
}

#[cfg(windows)]
impl Capture for WindowsCapture {
    fn displays(&mut self) -> Result<Vec<DisplayInfo>, CaptureError> {
        self.choose()?;
        match self {
            Self::Dxgi(capture) => capture.displays(),
            Self::Wgc(capture) => capture.displays(),
            Self::Gdi(capture) => capture.displays(),
            Self::Undecided => Err(CaptureError::DisplayGone),
        }
    }

    fn open(&mut self, display: i64, config: &CaptureConfig) -> Result<(), CaptureError> {
        self.choose()?;
        match self {
            Self::Dxgi(capture) => capture.open(display, config),
            Self::Wgc(capture) => capture.open(display, config),
            Self::Gdi(capture) => capture.open(display, config),
            Self::Undecided => Err(CaptureError::DisplayGone),
        }
    }

    fn reconfigure(&mut self, config: &CaptureConfig) -> Result<(), CaptureError> {
        match self {
            Self::Dxgi(capture) => capture.reconfigure(config),
            Self::Wgc(capture) => capture.reconfigure(config),
            Self::Gdi(capture) => capture.reconfigure(config),
            Self::Undecided => Err(CaptureError::Other("not open".to_string())),
        }
    }

    fn next_frame(&mut self, timeout: std::time::Duration) -> Result<Option<Frame>, CaptureError> {
        match self {
            Self::Dxgi(capture) => capture.next_frame(timeout),
            Self::Wgc(capture) => capture.next_frame(timeout),
            Self::Gdi(capture) => capture.next_frame(timeout),
            Self::Undecided => Err(CaptureError::Other("not open".to_string())),
        }
    }

    fn session_reason(&self) -> Option<String> {
        match self {
            Self::Dxgi(capture) => capture.session_reason(),
            Self::Wgc(capture) => capture.session_reason(),
            Self::Gdi(capture) => capture.session_reason(),
            Self::Undecided => None,
        }
    }

    fn close(&mut self) {
        match self {
            Self::Dxgi(capture) => capture.close(),
            Self::Wgc(capture) => capture.close(),
            Self::Gdi(capture) => capture.close(),
            Self::Undecided => {}
        }
    }
}
