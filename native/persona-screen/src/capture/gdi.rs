//! GDI screen capture: the fallback for a desktop DXGI desktop duplication cannot see. An indirect display (a virtual
//! display driver such as GameViewer's, or the one a remote-desktop tool installs) is a real desktop to GDI and to the
//! window manager, but it is not a DXGI output, so EnumOutputs answers DXGI_ERROR_NOT_FOUND for every adapter there.
//!
//! Each picture is a StretchBlt of the monitor into a top-down 32-bit DIB at the encoder's size, uploaded to a dynamic
//! D3D11 texture and handed to the shared NV12 converter. It is a CPU capture: slower than desktop duplication, and
//! it cannot read the secure desktop either (a UAC prompt, the lock screen, Ctrl+Alt+Del run on the Winlogon
//! desktop, which this reports as locked).
//!
//! Windows only.

use std::ffi::c_void;
use std::ptr::null_mut;
use std::time::{Duration, Instant};

use windows::core::PCWSTR;
use windows::Win32::Foundation::{HANDLE, LPARAM, RECT};
use windows::Win32::Graphics::Direct3D11::{ID3D11Device, ID3D11DeviceContext, ID3D11Texture2D};
use windows::Win32::Graphics::Gdi::{
    BitBlt, CreateCompatibleDC, CreateDIBSection, DeleteDC, DeleteObject, EnumDisplayDevicesW,
    EnumDisplayMonitors, GetDC, GetMonitorInfoW, ReleaseDC, SelectObject, BITMAPINFO,
    BITMAPINFOHEADER, DIB_RGB_COLORS, DISPLAY_DEVICEW, DISPLAY_DEVICE_ATTACHED_TO_DESKTOP, HBITMAP,
    HDC, HGDIOBJ, HMONITOR, MONITORINFO, RGBQUAD, SRCCOPY,
};
use windows::Win32::System::StationsAndDesktops::{
    CloseDesktop, GetUserObjectInformationW, OpenInputDesktop, DESKTOP_CONTROL_FLAGS,
    DESKTOP_READOBJECTS, UOI_NAME,
};
use windows::Win32::UI::WindowsAndMessaging::{
    DrawIconEx, GetCursorInfo, CURSORINFO, CURSOR_SHOWING, DI_NORMAL, HICON, MONITORINFOF_PRIMARY,
};

use super::convert::{bgra_texture, create_device, Nv12Converter, WindowsFrame};
use super::{Capture, CaptureConfig, CaptureError, DisplayInfo, Frame};
use crate::plan;

pub struct GdiCapture {
    device: Option<ID3D11Device>,
    context: Option<ID3D11DeviceContext>,
    converter: Option<Nv12Converter>,
    upload: Option<ID3D11Texture2D>,
    screen: Option<HDC>,
    memory: Option<HDC>,
    bitmap: Option<HBITMAP>,
    /// What the memory DC had selected before the DIB, restored before the DIB is deleted.
    previous: Option<HGDIOBJ>,
    bits: *mut u8,
    monitor: Option<RECT>,
    /// The monitor's size in pixels.
    source: (u32, u32),
    config: Option<CaptureConfig>,
    next_due: Option<Instant>,
    /// Whether the first picture's brightness statistics have been logged (a black or flat capture is worth knowing).
    reported: bool,
}

// The source is used from one pump thread at a time, behind the session's mutex.
unsafe impl Send for GdiCapture {}

/// One monitor as GDI sees it: its handle, its rectangle in desktop pixels and whether it is the primary one.
/// Windows.Graphics.Capture makes its capture item from the handle.
#[derive(Debug, Clone, Copy)]
pub(crate) struct Monitor {
    pub(crate) hmonitor: HMONITOR,
    pub(crate) rect: RECT,
    pub(crate) primary: bool,
}

impl Monitor {
    pub(crate) fn size(&self) -> (u32, u32) {
        (
            (self.rect.right - self.rect.left) as u32,
            (self.rect.bottom - self.rect.top) as u32,
        )
    }
}

unsafe extern "system" fn enum_monitor(
    hmonitor: HMONITOR,
    _hdc: HDC,
    _rect: *mut RECT,
    data: LPARAM,
) -> windows::core::BOOL {
    let monitors = &mut *(data.0 as *mut Vec<Monitor>);
    let mut info = MONITORINFO {
        cbSize: std::mem::size_of::<MONITORINFO>() as u32,
        ..Default::default()
    };
    if GetMonitorInfoW(hmonitor, &mut info).as_bool() {
        monitors.push(Monitor {
            hmonitor,
            rect: info.rcMonitor,
            primary: info.dwFlags & MONITORINFOF_PRIMARY != 0,
        });
    }
    true.into()
}

pub(crate) fn monitors() -> Vec<Monitor> {
    let mut monitors: Vec<Monitor> = Vec::new();
    unsafe {
        let _ = EnumDisplayMonitors(
            None,
            None,
            Some(enum_monitor),
            LPARAM(&mut monitors as *mut Vec<Monitor> as isize),
        );
    }
    monitors
}

/// How many display devices this session has, and how many of them are attached to the desktop.
///
/// A desktop with nothing attached (a headless machine, or a remote-access virtual display that is only on while a
/// client is connected) still reports a placeholder monitor to EnumDisplayMonitors, so "there is a monitor" does not
/// mean there is a picture: the window manager composes nothing and every backend reads black.
pub(crate) fn display_devices() -> (usize, usize) {
    let (mut attached, mut total) = (0usize, 0usize);
    let mut index = 0u32;
    loop {
        let mut device = DISPLAY_DEVICEW {
            cb: std::mem::size_of::<DISPLAY_DEVICEW>() as u32,
            ..Default::default()
        };
        if !unsafe { EnumDisplayDevicesW(PCWSTR::null(), index, &mut device, 0) }.as_bool() {
            break;
        }
        total += 1;
        if device.StateFlags.0 & DISPLAY_DEVICE_ATTACHED_TO_DESKTOP.0 != 0 {
            attached += 1;
        }
        index += 1;
    }
    (attached, total)
}

/// Whether no display is attached to this session's desktop.
pub(crate) fn headless() -> bool {
    display_devices().0 == 0
}

/// Whether this session's input desktop is not the ordinary one. The secure desktop (a UAC prompt, the lock screen,
/// Ctrl+Alt+Del) is the Winlogon desktop, which GDI cannot read from a user process.
pub fn input_desktop_blocked() -> bool {
    let desk =
        match unsafe { OpenInputDesktop(DESKTOP_CONTROL_FLAGS(0), false, DESKTOP_READOBJECTS) } {
            Ok(desk) => desk,
            Err(_) => return true,
        };
    let mut name = [0u16; 64];
    let mut needed: u32 = 0;
    let ok = unsafe {
        GetUserObjectInformationW(
            HANDLE(desk.0),
            UOI_NAME,
            Some(name.as_mut_ptr() as *mut c_void),
            (name.len() * 2) as u32,
            Some(&mut needed),
        )
        .is_ok()
    };
    unsafe {
        let _ = CloseDesktop(desk);
    }
    if !ok {
        return true;
    }
    let end = name.iter().position(|c| *c == 0).unwrap_or(name.len());
    let name = String::from_utf16_lossy(&name[..end]);
    !name.eq_ignore_ascii_case("Default")
}

/// Whether GDI can read this session's screen now: what --preflight reports when desktop duplication is unavailable.
pub fn probe() -> bool {
    if input_desktop_blocked() {
        return false;
    }
    let dc = unsafe { GetDC(None) };
    if dc.0.is_null() {
        return false;
    }
    unsafe {
        let _ = ReleaseDC(None, dc);
    }
    !monitors().is_empty()
}

/// The monitors as --diagnose prints them.
pub fn describe() -> Vec<String> {
    let mut lines = Vec::new();
    lines.push(format!(
        "gdi: input desktop blocked={}",
        input_desktop_blocked()
    ));
    let (attached, total) = display_devices();
    lines.push(format!(
        "gdi: display devices: {attached} of {total} attached to the desktop"
    ));
    if attached == 0 {
        lines.push(
            "gdi: no display is attached to the desktop (headless): nothing is composed, so every backend reads black"
                .to_string(),
        );
    }
    let monitors = monitors();
    if monitors.is_empty() {
        lines.push("gdi: no monitors".to_string());
    }
    for (i, m) in monitors.iter().enumerate() {
        lines.push(format!(
            "gdi: monitor {i}: rect=({}, {})..({}, {}) primary={}",
            m.rect.left, m.rect.top, m.rect.right, m.rect.bottom, m.primary
        ));
    }
    lines
}

impl GdiCapture {
    pub fn new() -> Result<Self, CaptureError> {
        let (device, context) = create_device()?;
        Ok(Self {
            device: Some(device),
            context: Some(context),
            converter: None,
            upload: None,
            screen: None,
            memory: None,
            bitmap: None,
            previous: None,
            bits: null_mut(),
            monitor: None,
            source: (0, 0),
            config: None,
            next_due: None,
            reported: false,
        })
    }

    fn release(&mut self) {
        if let Some(memory) = self.memory.take() {
            if let Some(previous) = self.previous.take() {
                unsafe {
                    let _ = SelectObject(memory, previous);
                }
            }
            if let Some(bitmap) = self.bitmap.take() {
                unsafe {
                    let _ = DeleteObject(HGDIOBJ(bitmap.0));
                }
            }
            unsafe {
                let _ = DeleteDC(memory);
            }
        }
        if let Some(screen) = self.screen.take() {
            unsafe {
                let _ = ReleaseDC(None, screen);
            }
        }
        self.converter = None;
        self.upload = None;
        self.bits = null_mut();
        self.monitor = None;
        self.config = None;
        self.next_due = None;
    }

    /// The index among the current monitors of the one being captured (for reconfigure).
    fn monitor_index(&self) -> i64 {
        let Some(rect) = self.monitor else { return 0 };
        monitors()
            .iter()
            .position(|m| {
                m.rect.left == rect.left
                    && m.rect.top == rect.top
                    && m.rect.right == rect.right
                    && m.rect.bottom == rect.bottom
            })
            .map(|i| i as i64)
            .unwrap_or(0)
    }
}

impl Capture for GdiCapture {
    fn displays(&mut self) -> Result<Vec<DisplayInfo>, CaptureError> {
        let monitors = monitors();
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
        self.release();
        if input_desktop_blocked() {
            return Err(CaptureError::SecureDesktop);
        }
        if headless() {
            eprintln!("persona-screen: gdi: no display is attached to the desktop; there is no picture to read");
        }
        let monitors = monitors();
        let wanted = if display < 0 { 0 } else { display as usize };
        let monitor = *monitors
            .get(wanted)
            .or_else(|| monitors.iter().find(|m| m.primary))
            .or_else(|| monitors.first())
            .ok_or(CaptureError::DisplayGone)?;
        let screen = unsafe { GetDC(None) };
        if screen.0.is_null() {
            return Err(CaptureError::Other("GetDC failed".to_string()));
        }
        let memory = unsafe { CreateCompatibleDC(Some(screen)) };
        if memory.0.is_null() {
            unsafe {
                let _ = ReleaseDC(None, screen);
            }
            return Err(CaptureError::Other("CreateCompatibleDC failed".to_string()));
        }
        // Top-down (negative height) 32-bit BGRA at the monitor's own size: BitBlt is a plain copy, and the video
        // processor scales it on the GPU (a CPU StretchBlt with halftoning costs ten times as much).
        let header = BITMAPINFOHEADER {
            biSize: std::mem::size_of::<BITMAPINFOHEADER>() as u32,
            biWidth: monitor.size().0 as i32,
            biHeight: -(monitor.size().1 as i32),
            biPlanes: 1,
            biBitCount: 32,
            biCompression: 0, // BI_RGB
            ..Default::default()
        };
        let info = BITMAPINFO {
            bmiHeader: header,
            bmiColors: [RGBQUAD::default(); 1],
        };
        let mut bits: *mut c_void = null_mut();
        let bitmap = match unsafe {
            CreateDIBSection(Some(memory), &info, DIB_RGB_COLORS, &mut bits, None, 0)
        } {
            Ok(bitmap) if !bitmap.0.is_null() && !bits.is_null() => bitmap,
            other => {
                unsafe {
                    let _ = DeleteDC(memory);
                    let _ = ReleaseDC(None, screen);
                }
                return Err(CaptureError::Other(format!("CreateDIBSection: {other:?}")));
            }
        };
        let previous = unsafe { SelectObject(memory, HGDIOBJ(bitmap.0)) };
        let device = self
            .device
            .as_ref()
            .ok_or_else(|| CaptureError::Other("no device".to_string()))?;
        let context = self
            .context
            .as_ref()
            .ok_or_else(|| CaptureError::Other("no context".to_string()))?;
        let converter = Nv12Converter::new(device, context, monitor.size(), config)?;
        let upload = bgra_texture(device, monitor.size().0, monitor.size().1)?;
        self.screen = Some(screen);
        self.memory = Some(memory);
        self.bitmap = Some(bitmap);
        self.previous = Some(previous);
        self.bits = bits as *mut u8;
        self.monitor = Some(monitor.rect);
        self.source = monitor.size();
        self.config = Some(config.clone());
        self.converter = Some(converter);
        self.upload = Some(upload);
        self.next_due = Some(Instant::now());
        Ok(())
    }

    fn reconfigure(&mut self, config: &CaptureConfig) -> Result<(), CaptureError> {
        let id = self.monitor_index();
        self.open(id, config)
    }

    fn next_frame(&mut self, timeout: Duration) -> Result<Option<Frame>, CaptureError> {
        let (Some(screen), Some(memory), Some(monitor)) = (self.screen, self.memory, self.monitor)
        else {
            return Err(CaptureError::Other("not open".to_string()));
        };
        let Some(config) = self.config.clone() else {
            return Err(CaptureError::Other("not open".to_string()));
        };
        // Pace to the requested frame rate: a picture that comes too early waits for its turn.
        if let Some(due) = self.next_due {
            let now = Instant::now();
            if now < due {
                if due - now > timeout {
                    return Ok(None);
                }
                std::thread::sleep(due - now);
            }
        }
        self.next_due = Some(
            Instant::now() + Duration::from_nanos(1_000_000_000u64 / config.fps.max(1) as u64),
        );

        let (sw, sh) = (self.source.0 as i32, self.source.1 as i32);
        let ok = unsafe {
            BitBlt(
                memory,
                0,
                0,
                sw,
                sh,
                Some(screen),
                monitor.left,
                monitor.top,
                SRCCOPY,
            )
            .is_ok()
        };
        if !ok {
            // The secure desktop, or the session went away: report it and let the tick resume later.
            let blocked = input_desktop_blocked();
            eprintln!(
                "persona-screen: gdi capture failed (BitBlt), input desktop blocked={blocked}"
            );
            return if blocked {
                Err(CaptureError::SecureDesktop)
            } else {
                Ok(None)
            };
        }
        self.draw_cursor(memory, monitor, self.source.0 as i32, self.source.1 as i32);
        self.report_once();

        let upload = self
            .upload
            .as_ref()
            .ok_or_else(|| CaptureError::Other("no upload texture".to_string()))?;
        let context = self
            .context
            .as_ref()
            .ok_or_else(|| CaptureError::Other("no context".to_string()))?;
        // The DIB's rows are tightly packed top-down: one UpdateSubresource of the whole picture.
        let row = self.source.0 * 4;
        unsafe { context.UpdateSubresource(upload, 0, None, self.bits as *const c_void, row, 0) };
        let converter = self
            .converter
            .as_ref()
            .ok_or_else(|| CaptureError::Other("no converter".to_string()))?;
        let texture = converter.convert(upload)?;
        let device = self
            .device
            .as_ref()
            .ok_or_else(|| CaptureError::Other("no device".to_string()))?;
        Ok(Some(Frame {
            captured_micros: 0,
            payload: Box::new(WindowsFrame {
                texture,
                device: device.clone(),
            }),
        }))
    }

    fn session_reason(&self) -> Option<String> {
        if input_desktop_blocked() {
            Some(plan::LOCKED.to_string())
        } else {
            None
        }
    }

    fn close(&mut self) {
        self.release();
    }
}

impl GdiCapture {
    /// Logs the first picture's mean brightness and its spread over a sparse sample of pixels: a capture that is
    /// all black, or all one colour, shows up here instead of only in a tiny encoded stream.
    fn report_once(&mut self) {
        if self.reported || self.bits.is_null() {
            return;
        }
        self.reported = true;
        let (w, h) = (self.source.0 as usize, self.source.1 as usize);
        let pixels = w * h;
        if pixels == 0 {
            return;
        }
        let step = (pixels / 4096).max(1);
        let (mut sum, mut sum_sq, mut count) = (0f64, 0f64, 0u64);
        let mut i = 0usize;
        while i < pixels {
            let p = unsafe { self.bits.add(i * 4) };
            let (b, g, r) = unsafe { (*p as f64, *p.add(1) as f64, *p.add(2) as f64) };
            let luma = 0.2126 * r + 0.7152 * g + 0.0722 * b;
            sum += luma;
            sum_sq += luma * luma;
            count += 1;
            i += step;
        }
        let mean = sum / count as f64;
        let variance = (sum_sq / count as f64 - mean * mean).max(0.0);
        eprintln!(
            "persona-screen: gdi picture {w}x{h}: mean luma {mean:.1} of 255, std dev {:.1}",
            variance.sqrt()
        );
        if mean == 0.0 && headless() {
            eprintln!("persona-screen: gdi: the picture is black because no display is attached to the desktop");
        }
    }

    /// Draws the cursor onto the captured picture at its scaled position, so the fallback shows the pointer too.
    fn draw_cursor(&self, memory: HDC, monitor: RECT, width: i32, height: i32) {
        let mut info = CURSORINFO {
            cbSize: std::mem::size_of::<CURSORINFO>() as u32,
            ..Default::default()
        };
        if unsafe { GetCursorInfo(&mut info) }.is_err() || info.flags.0 & CURSOR_SHOWING.0 == 0 {
            return;
        }
        let (sw, sh) = (self.source.0 as f64, self.source.1 as f64);
        if sw <= 0.0 || sh <= 0.0 {
            return;
        }
        let x = ((info.ptScreenPos.x - monitor.left) as f64 * width as f64 / sw) as i32;
        let y = ((info.ptScreenPos.y - monitor.top) as f64 * height as f64 / sh) as i32;
        unsafe {
            let _ = DrawIconEx(
                memory,
                x,
                y,
                HICON(info.hCursor.0),
                0,
                0,
                0,
                None,
                DI_NORMAL,
            );
        }
    }
}

impl Drop for GdiCapture {
    fn drop(&mut self) {
        self.release();
    }
}
