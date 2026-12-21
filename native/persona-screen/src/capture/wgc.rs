//! Windows.Graphics.Capture: the backend for a desktop that has no DXGI output but is still composed by the window
//! manager. An indirect display (a virtual display driver) is such a desktop: desktop duplication enumerates no output
//! for it and GDI reads a black surface, but Windows.Graphics.Capture takes the composition result, which exists for
//! every monitor the desktop spans.
//!
//! The frame pool is free-threaded and polled: no dispatcher, no event handler, the pump asks for the next frame like
//! any other backend. The pool's surface is copied into a texture of our own and handed to the shared NV12 converter,
//! which scales it to the encoder's size. The cursor is part of the composition, so it comes with the picture.
//!
//! What this backend gives up: the system draws its capture border around the monitor being captured unless the app has
//! borderless access (GraphicsCaptureAccess, which needs the user's consent), so a local viewer sees it. A remote
//! viewer never does.
//!
//! Windows only.

use std::ffi::c_void;
use std::ptr::null_mut;
use std::time::{Duration, Instant};

use windows::core::Interface;
use windows::Graphics::Capture::{
    Direct3D11CaptureFramePool, GraphicsCaptureItem, GraphicsCaptureSession,
};
use windows::Graphics::DirectX::Direct3D11::IDirect3DDevice;
use windows::Graphics::DirectX::DirectXPixelFormat;
use windows::Win32::Foundation::{HWND, RECT};
use windows::Win32::Graphics::Direct3D11::{
    ID3D11Device, ID3D11DeviceContext, ID3D11Texture2D, D3D11_BOX, D3D11_TEXTURE2D_DESC,
};
use windows::Win32::Graphics::Dxgi::IDXGIDevice;
use windows::Win32::Graphics::Gdi::HMONITOR;
use windows::Win32::System::WinRT::Direct3D11::{
    CreateDirect3D11DeviceFromDXGIDevice, IDirect3DDxgiInterfaceAccess,
};
use windows::Win32::System::WinRT::Graphics::Capture::IGraphicsCaptureItemInterop;
use windows::Win32::UI::WindowsAndMessaging::{
    FindWindowW, GetDesktopWindow, GetShellWindow, GetWindowRect,
};

use super::convert::{bgra_texture, create_device, Nv12Converter, WindowsFrame};
use super::gdi;
use super::{Capture, CaptureConfig, CaptureError, DisplayInfo, Frame};
use crate::plan;

#[link(name = "ole32")]
extern "system" {
    fn CoInitializeEx(reserved: *mut c_void, co_init: u32) -> windows::core::HRESULT;
}

/// Windows Runtime needs this thread in an apartment before its factories are used.
pub(crate) fn winrt_init() {
    // COINIT_MULTITHREADED. Already initialised (S_FALSE) or initialised as another apartment (RPC_E_CHANGED_MODE) are
    // both fine for a free-threaded frame pool.
    unsafe {
        let _ = CoInitializeEx(null_mut(), 0);
    }
}

fn interop() -> Result<IGraphicsCaptureItemInterop, CaptureError> {
    windows::core::factory::<GraphicsCaptureItem, IGraphicsCaptureItemInterop>()
        .map_err(|e| CaptureError::Other(format!("GraphicsCaptureItem factory: {e}")))
}

/// The capture item for a monitor, made without the picker.
fn capture_item(monitor: HMONITOR) -> Result<GraphicsCaptureItem, CaptureError> {
    let interop = interop()?;
    unsafe { interop.CreateForMonitor(monitor) }
        .map_err(|e| CaptureError::Other(format!("CreateForMonitor: {e}")))
}

/// The capture item for one window, made without the picker.
pub(crate) fn window_item(window: HWND) -> Result<GraphicsCaptureItem, CaptureError> {
    let interop = interop()?;
    unsafe { interop.CreateForWindow(window) }
        .map_err(|e| CaptureError::Other(format!("CreateForWindow: {e}")))
}

/// Windows worth trying for a capture item when the desktop has no monitor that gives one: the shell's desktop
/// window, the taskbar and the desktop window itself.
pub(crate) fn candidate_windows() -> Vec<(&'static str, HWND)> {
    let mut windows = Vec::new();
    let shell = unsafe { GetShellWindow() };
    if !shell.0.is_null() {
        windows.push(("shell window", shell));
    }
    let class = windows::core::HSTRING::from("Shell_TrayWnd");
    if let Ok(taskbar) = unsafe { FindWindowW(&class, windows::core::PCWSTR::null()) } {
        if !taskbar.0.is_null() {
            windows.push(("taskbar", taskbar));
        }
    }
    let desktop = unsafe { GetDesktopWindow() };
    if !desktop.0.is_null() {
        windows.push(("desktop window", desktop));
    }
    windows
}

/// Whether the primary monitor can be captured this way.
pub fn probe() -> bool {
    winrt_init();
    let monitors = gdi::monitors();
    let Some(monitor) = monitors
        .iter()
        .find(|m| m.primary)
        .or_else(|| monitors.first())
    else {
        return false;
    };
    capture_item(monitor.hmonitor).is_ok()
}

/// What --diagnose prints for this backend: the monitor item, then the windows that can stand in for one when the
/// desktop has no display attached.
pub fn describe() -> Vec<String> {
    winrt_init();
    let monitors = gdi::monitors();
    let mut lines = Vec::new();
    match monitors
        .iter()
        .find(|m| m.primary)
        .or_else(|| monitors.first())
    {
        Some(monitor) => match capture_item(monitor.hmonitor) {
            Ok(item) => match item.Size() {
                Ok(size) => lines.push(format!(
                    "wgc: primary monitor capture item: ok, {}x{}",
                    size.Width, size.Height
                )),
                Err(e) => lines.push(format!(
                    "wgc: primary monitor capture item: Size failed: {e}"
                )),
            },
            Err(e) => lines.push(format!("wgc: primary monitor capture item: {e:?}")),
        },
        None => lines.push("wgc: no monitors".to_string()),
    }
    for (label, window) in candidate_windows() {
        match window_item(window) {
            Ok(item) => match item.Size() {
                Ok(size) => lines.push(format!(
                    "wgc: {label} capture item: ok, {}x{}",
                    size.Width, size.Height
                )),
                Err(e) => lines.push(format!("wgc: {label} capture item: Size failed: {e}")),
            },
            Err(e) => lines.push(format!("wgc: {label} capture item: {e:?}")),
        }
    }
    lines
}

pub struct WgcCapture {
    device: Option<ID3D11Device>,
    context: Option<ID3D11DeviceContext>,
    session: Option<GraphicsCaptureSession>,
    pool: Option<Direct3D11CaptureFramePool>,
    item: Option<GraphicsCaptureItem>,
    converter: Option<Nv12Converter>,
    scratch: Option<ID3D11Texture2D>,
    /// The size the frame pool hands out, in pixels.
    source: (u32, u32),
    config: Option<CaptureConfig>,
    next_due: Option<Instant>,
    /// Whether the first picture's brightness statistics have been logged.
    reported: bool,
    /// How many pictures the frame pool has handed over since it was opened.
    frames: u64,
    /// Whether the twentieth picture's brightness statistics have been logged (a still window shows up there).
    reported_late: bool,
    /// Capture this window instead of a monitor (--window).
    window: Option<HWND>,
}

// The source is used from one pump thread at a time, behind the session's mutex.
unsafe impl Send for WgcCapture {}

impl WgcCapture {
    pub fn new() -> Result<Self, CaptureError> {
        let (device, context) = create_device()?;
        Ok(Self {
            device: Some(device),
            context: Some(context),
            session: None,
            pool: None,
            item: None,
            converter: None,
            scratch: None,
            source: (0, 0),
            config: None,
            next_due: None,
            reported: false,
            frames: 0,
            reported_late: false,
            window: None,
        })
    }

    /// Captures one window instead of a monitor: the diagnostics path, for a desktop with no display attached and so
    /// no monitor capture item to make.
    pub fn for_window(window: HWND) -> Result<Self, CaptureError> {
        let mut capture = Self::new()?;
        capture.window = Some(window);
        Ok(capture)
    }

    fn device(&self) -> Result<&ID3D11Device, CaptureError> {
        self.device
            .as_ref()
            .ok_or_else(|| CaptureError::Other("no device".to_string()))
    }

    fn context(&self) -> Result<&ID3D11DeviceContext, CaptureError> {
        self.context
            .as_ref()
            .ok_or_else(|| CaptureError::Other("no context".to_string()))
    }

    /// Logs the first picture's mean brightness and spread, read back from the captured texture: a capture that is all
    /// black, or all one colour, shows up here instead of only in a tiny encoded stream.
    fn report_once(&mut self, texture: &ID3D11Texture2D, late: bool) {
        if late {
            self.reported_late = true;
        } else {
            self.reported = true;
        }
        let (Ok(device), Ok(context)) = (self.device(), self.context()) else {
            return;
        };
        let (w, h) = self.source;
        if w == 0 || h == 0 {
            return;
        }
        let desc = D3D11_TEXTURE2D_DESC {
            Width: w,
            Height: h,
            MipLevels: 1,
            ArraySize: 1,
            Format: windows::Win32::Graphics::Dxgi::Common::DXGI_FORMAT_B8G8R8A8_UNORM,
            SampleDesc: windows::Win32::Graphics::Dxgi::Common::DXGI_SAMPLE_DESC {
                Count: 1,
                Quality: 0,
            },
            Usage: windows::Win32::Graphics::Direct3D11::D3D11_USAGE_STAGING,
            BindFlags: 0,
            CPUAccessFlags: windows::Win32::Graphics::Direct3D11::D3D11_CPU_ACCESS_READ.0 as u32,
            MiscFlags: 0,
        };
        let mut staging: Option<ID3D11Texture2D> = None;
        if unsafe { device.CreateTexture2D(&desc, None, Some(&mut staging)) }.is_err() {
            return;
        }
        let Some(staging) = staging else { return };
        unsafe { context.CopyResource(&staging, texture) };
        let mut mapped = windows::Win32::Graphics::Direct3D11::D3D11_MAPPED_SUBRESOURCE::default();
        if unsafe {
            context.Map(
                &staging,
                0,
                windows::Win32::Graphics::Direct3D11::D3D11_MAP_READ,
                0,
                Some(&mut mapped),
            )
        }
        .is_err()
        {
            return;
        }
        let pixels = w as usize * h as usize;
        let step = (pixels / 4096).max(1);
        let (mut sum, mut sum_sq, mut count) = (0f64, 0f64, 0u64);
        let mut i = 0usize;
        while i < pixels {
            let p = unsafe {
                (mapped.pData as *const u8)
                    .add((i / w as usize) * mapped.RowPitch as usize + (i % w as usize) * 4)
            };
            let (b, g, r) = unsafe { (*p as f64, *p.add(1) as f64, *p.add(2) as f64) };
            let luma = 0.2126 * r + 0.7152 * g + 0.0722 * b;
            sum += luma;
            sum_sq += luma * luma;
            count += 1;
            i += step;
        }
        unsafe { context.Unmap(&staging, 0) };
        if count == 0 {
            return;
        }
        let mean = sum / count as f64;
        let variance = (sum_sq / count as f64 - mean * mean).max(0.0);
        let when = if late { " at frame 20" } else { "" };
        eprintln!(
            "persona-screen: wgc picture {w}x{h}{when}: mean luma {mean:.1} of 255, std dev {:.1}",
            variance.sqrt()
        );
    }
}

impl Capture for WgcCapture {
    fn displays(&mut self) -> Result<Vec<DisplayInfo>, CaptureError> {
        if let Some(window) = self.window {
            let mut rect = RECT::default();
            unsafe { GetWindowRect(window, &mut rect) }
                .map_err(|e| CaptureError::Other(format!("GetWindowRect: {e}")))?;
            let width = (rect.right - rect.left).max(2) as i64;
            let height = (rect.bottom - rect.top).max(2) as i64;
            return Ok(vec![DisplayInfo {
                id: 0,
                points: (width, height),
                pixels: (width, height),
                main: true,
            }]);
        }
        let monitors = gdi::monitors();
        if monitors.is_empty() {
            return Err(CaptureError::DisplayGone);
        }
        let mut displays: Vec<DisplayInfo> = monitors
            .iter()
            .enumerate()
            .map(|(i, m)| {
                let size = m.size();
                DisplayInfo {
                    id: i as i64,
                    points: (size.0 as i64, size.1 as i64),
                    pixels: (size.0 as i64, size.1 as i64),
                    main: m.primary,
                }
            })
            .collect();
        if !displays.iter().any(|d| d.main) {
            if let Some(first) = displays.first_mut() {
                first.main = true;
            }
        }
        Ok(displays)
    }

    fn open(&mut self, display: i64, config: &CaptureConfig) -> Result<(), CaptureError> {
        self.close();
        winrt_init();
        if gdi::input_desktop_blocked() {
            return Err(CaptureError::SecureDesktop);
        }
        let item = match self.window {
            Some(window) => window_item(window)?,
            None => {
                let monitors = gdi::monitors();
                let wanted = if display < 0 { 0 } else { display as usize };
                let monitor = monitors
                    .get(wanted)
                    .or_else(|| monitors.iter().find(|m| m.primary))
                    .or_else(|| monitors.first())
                    .copied()
                    .ok_or(CaptureError::DisplayGone)?;
                capture_item(monitor.hmonitor)?
            }
        };
        let size = item
            .Size()
            .map_err(|e| CaptureError::Other(format!("GraphicsCaptureItem::Size: {e}")))?;
        if size.Width <= 0 || size.Height <= 0 {
            return Err(CaptureError::DisplayGone);
        }
        let device = self.device()?;
        let context = self.context()?;
        let dxgi: IDXGIDevice = device
            .cast()
            .map_err(|e| CaptureError::Other(format!("IDXGIDevice: {e}")))?;
        let direct: IDirect3DDevice = unsafe { CreateDirect3D11DeviceFromDXGIDevice(&dxgi) }
            .and_then(|inspectable| inspectable.cast())
            .map_err(|e| {
                CaptureError::Other(format!("CreateDirect3D11DeviceFromDXGIDevice: {e}"))
            })?;
        let pool = Direct3D11CaptureFramePool::CreateFreeThreaded(
            &direct,
            DirectXPixelFormat::B8G8R8A8UIntNormalized,
            2,
            size,
        )
        .map_err(|e| CaptureError::Other(format!("CreateFreeThreaded: {e}")))?;
        let session = pool
            .CreateCaptureSession(&item)
            .map_err(|e| CaptureError::Other(format!("CreateCaptureSession: {e}")))?;
        let _ = session.SetIsCursorCaptureEnabled(true);
        // Borderless needs the user's consent (GraphicsCaptureAccess); when it is refused the border stays, which only a
        // viewer at the monitor sees.
        let _ = session.SetIsBorderRequired(false);
        session
            .StartCapture()
            .map_err(|e| CaptureError::Other(format!("StartCapture: {e}")))?;

        let source = (size.Width as u32, size.Height as u32);
        let converter = Nv12Converter::new(device, context, source, config)?;
        let scratch = bgra_texture(device, source.0, source.1)?;
        self.session = Some(session);
        self.pool = Some(pool);
        self.item = Some(item);
        self.converter = Some(converter);
        self.scratch = Some(scratch);
        self.source = source;
        self.config = Some(config.clone());
        self.next_due = Some(Instant::now());
        self.reported = false;
        self.frames = 0;
        self.reported_late = false;
        Ok(())
    }

    fn reconfigure(&mut self, config: &CaptureConfig) -> Result<(), CaptureError> {
        let resized = self
            .config
            .as_ref()
            .map(|c| c.width != config.width || c.height != config.height)
            .unwrap_or(true);
        self.config = Some(config.clone());
        if resized {
            let (device, context, source) = (self.device()?, self.context()?, self.source);
            self.converter = Some(Nv12Converter::new(device, context, source, config)?);
        }
        Ok(())
    }

    fn next_frame(&mut self, timeout: Duration) -> Result<Option<Frame>, CaptureError> {
        let Some(pool) = self.pool.as_ref().cloned() else {
            return Err(CaptureError::Other("not open".to_string()));
        };
        let Some(config) = self.config.clone() else {
            return Err(CaptureError::Other("not open".to_string()));
        };
        let start = Instant::now();
        let frame = loop {
            if let Ok(frame) = pool.TryGetNextFrame() {
                break Some(frame);
            }
            if start.elapsed() >= timeout {
                break None;
            }
            std::thread::sleep(Duration::from_millis(2));
        };
        let Some(frame) = frame else { return Ok(None) };

        // Pace to the requested frame rate: a picture that comes early waits for its turn.
        if let Some(due) = self.next_due {
            let now = Instant::now();
            if now < due {
                if due - now > timeout {
                    let _ = frame.Close();
                    return Ok(None);
                }
                std::thread::sleep(due - now);
            }
        }
        self.next_due = Some(
            Instant::now() + Duration::from_nanos(1_000_000_000u64 / config.fps.max(1) as u64),
        );

        let taken = (|| -> Result<ID3D11Texture2D, CaptureError> {
            let surface = frame.Surface().map_err(|e| {
                CaptureError::Other(format!("Direct3D11CaptureFrame::Surface: {e}"))
            })?;
            let access: IDirect3DDxgiInterfaceAccess = surface
                .cast()
                .map_err(|e| CaptureError::Other(format!("IDirect3DDxgiInterfaceAccess: {e}")))?;
            let texture: ID3D11Texture2D = unsafe { access.GetInterface() }.map_err(|e| {
                CaptureError::Other(format!("IDirect3DDxgiInterfaceAccess::GetInterface: {e}"))
            })?;
            let mut desc = D3D11_TEXTURE2D_DESC::default();
            unsafe { texture.GetDesc(&mut desc) };
            // Copy the picture into a texture of our own (the frame's surface goes back to the pool with the frame).
            let (w, h) = (
                desc.Width.min(self.source.0),
                desc.Height.min(self.source.1),
            );
            let region = D3D11_BOX {
                left: 0,
                top: 0,
                front: 0,
                right: w,
                bottom: h,
                back: 1,
            };
            let scratch = bgra_texture(self.device()?, self.source.0, self.source.1)?;
            unsafe {
                self.context()?.CopySubresourceRegion(
                    &scratch,
                    0,
                    0,
                    0,
                    0,
                    &texture,
                    0,
                    Some(&region),
                )
            };
            Ok(scratch)
        })();
        let _ = frame.Close();
        let scratch = taken?;
        self.frames += 1;
        if !self.reported {
            self.report_once(&scratch, false);
        } else if self.frames == 20 && !self.reported_late {
            self.report_once(&scratch, true);
        }
        let converter = self
            .converter
            .as_ref()
            .ok_or_else(|| CaptureError::Other("no converter".to_string()))?;
        let texture = converter.convert(&scratch)?;
        let device = self.device()?.clone();
        Ok(Some(Frame {
            captured_micros: 0,
            payload: Box::new(WindowsFrame { texture, device }),
        }))
    }

    fn session_reason(&self) -> Option<String> {
        if gdi::input_desktop_blocked() {
            Some(plan::LOCKED.to_string())
        } else {
            None
        }
    }

    fn close(&mut self) {
        if self.frames > 0 {
            eprintln!("persona-screen: wgc frames delivered: {}", self.frames);
            self.frames = 0;
        }
        if let Some(session) = self.session.take() {
            let _ = session.Close();
        }
        if let Some(pool) = self.pool.take() {
            let _ = pool.Close();
        }
        // A capture item has no Close method; dropping it releases it.
        self.item = None;
        self.converter = None;
        self.scratch = None;
        self.config = None;
        self.next_due = None;
    }
}

impl Drop for WgcCapture {
    fn drop(&mut self) {
        self.close();
    }
}
