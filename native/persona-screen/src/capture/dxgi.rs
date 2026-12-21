//! DXGI desktop duplication capture. The desktop surface is copied into a texture of our own, then the shared NV12
//! converter (convert.rs) scales it to the encoder's size and converts it on the GPU, so no pixel crosses to the CPU.
//!
//! What limits this backend is Windows, not the code: a process in the signed-in user's session cannot read the secure
//! desktop (a UAC prompt, the lock screen, Ctrl+Alt+Del). IDXGIOutput1::DuplicateOutput answers E_ACCESSDENIED there
//! and AcquireNextFrame answers DXGI_ERROR_ACCESS_LOST after a desktop switch, so the backend reports the session as
//! locked and reopens when it comes back (docs/extensions/computer-use.md "Linux and Windows desktops", "Windows").
//!
//! Desktop duplication also needs a DXGI output for the desktop. A desktop that lives on an indirect display (a
//! virtual display driver) has none: EnumOutputs answers DXGI_ERROR_NOT_FOUND for every adapter. That case is not an
//! error here; capture::WindowsCapture falls back to the GDI backend (gdi.rs).
//!
//! Windows only.

use std::time::{Duration, Instant};

use windows::core::Interface;
use windows::Win32::Foundation::E_ACCESSDENIED;
use windows::Win32::Graphics::Direct3D11::{ID3D11Device, ID3D11DeviceContext, ID3D11Texture2D};
use windows::Win32::Graphics::Dxgi::{
    CreateDXGIFactory1, IDXGIAdapter1, IDXGIFactory1, IDXGIOutput, IDXGIOutput1,
    IDXGIOutputDuplication, IDXGIResource, DXGI_ERROR_ACCESS_LOST, DXGI_ERROR_INVALID_CALL,
    DXGI_ERROR_SESSION_DISCONNECTED, DXGI_ERROR_WAIT_TIMEOUT,
};

use super::convert::{bgra_texture, create_device, Nv12Converter, WindowsFrame};
use super::{Capture, CaptureConfig, CaptureError, DisplayInfo, Frame};
use crate::plan;

pub struct DxgiCapture {
    device: Option<ID3D11Device>,
    context: Option<ID3D11DeviceContext>,
    duplication: Option<IDXGIOutputDuplication>,
    converter: Option<Nv12Converter>,
    output_index: u32,
    /// The desktop output's size in pixels.
    source: (u32, u32),
    config: Option<CaptureConfig>,
    /// When the next picture may be taken (the requested frame rate).
    next_due: Option<Instant>,
    /// Why capture cannot run now (a paused reason), for session_reason().
    blocked: Option<String>,
}

// The source is used from one pump thread at a time, behind the session's mutex.
unsafe impl Send for DxgiCapture {}

/// A NUL-terminated UTF-16 name as a String.
fn wide_name(chars: &[u16]) -> String {
    let end = chars.iter().position(|c| *c == 0).unwrap_or(chars.len());
    String::from_utf16_lossy(&chars[..end])
}

impl DxgiCapture {
    pub fn new() -> Result<Self, CaptureError> {
        let (device, context) = create_device()?;
        Ok(Self {
            device: Some(device),
            context: Some(context),
            duplication: None,
            converter: None,
            output_index: 0,
            source: (0, 0),
            config: None,
            next_due: None,
            blocked: None,
        })
    }

    /// Whether the desktop can be duplicated right now.
    pub fn probe() -> bool {
        let Ok(capture) = Self::new() else {
            return false;
        };
        capture.try_duplicate(0).is_ok()
    }

    /// A plain-text walk of this machine's DXGI adapters and outputs, and what duplicating each one answers: what
    /// --diagnose prints.
    pub fn diagnose() -> Vec<String> {
        let mut lines = Vec::new();
        let factory: IDXGIFactory1 = match unsafe { CreateDXGIFactory1() } {
            Ok(factory) => factory,
            Err(e) => {
                lines.push(format!("dxgi: CreateDXGIFactory1: {e}"));
                return lines;
            }
        };
        let device = match create_device() {
            Ok((device, _)) => {
                lines.push("dxgi: D3D11CreateDevice: ok".to_string());
                Some(device)
            }
            Err(e) => {
                lines.push(format!("dxgi: D3D11CreateDevice: {e:?}"));
                None
            }
        };
        let mut adapter_index = 0u32;
        loop {
            let adapter: IDXGIAdapter1 = match unsafe { factory.EnumAdapters1(adapter_index) } {
                Ok(adapter) => adapter,
                Err(e) => {
                    lines.push(format!("dxgi: adapter {adapter_index}: none ({e})"));
                    break;
                }
            };
            match unsafe { adapter.GetDesc1() } {
                Ok(desc) => lines.push(format!(
                    "dxgi: adapter {adapter_index}: {} vendor={:#06x} device={:#06x} memory_mb={}",
                    wide_name(&desc.Description),
                    desc.VendorId,
                    desc.DeviceId,
                    desc.DedicatedVideoMemory / (1024 * 1024)
                )),
                Err(e) => lines.push(format!("dxgi: adapter {adapter_index}: GetDesc1: {e}")),
            }
            let mut output_index = 0u32;
            loop {
                let output: IDXGIOutput = match unsafe { adapter.EnumOutputs(output_index) } {
                    Ok(output) => output,
                    Err(e) => {
                        lines.push(format!("dxgi:   output {output_index}: none ({e})"));
                        break;
                    }
                };
                match unsafe { output.GetDesc() } {
                    Ok(desc) => {
                        let rect = desc.DesktopCoordinates;
                        lines.push(format!(
                            "dxgi:   output {output_index}: attached={} rotation={:?} rect=({}, {})..({}, {})",
                            desc.AttachedToDesktop.as_bool(),
                            desc.Rotation,
                            rect.left,
                            rect.top,
                            rect.right,
                            rect.bottom
                        ));
                    }
                    Err(e) => lines.push(format!("dxgi:   output {output_index}: GetDesc: {e}")),
                }
                if let Some(device) = &device {
                    match output.cast::<IDXGIOutput1>() {
                        Ok(output1) => match unsafe { output1.DuplicateOutput(device) } {
                            Ok(_) => lines.push("dxgi:     DuplicateOutput: ok".to_string()),
                            Err(e) => lines.push(format!(
                                "dxgi:     DuplicateOutput: {e} (hr={:#010x})",
                                e.code().0
                            )),
                        },
                        Err(e) => lines.push(format!("dxgi:     IDXGIOutput1: {e}")),
                    }
                }
                output_index += 1;
            }
            adapter_index += 1;
        }
        lines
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

    /// Output number "index" (across adapters, in enumeration order) and its size in pixels.
    fn output(index: u32) -> Result<(IDXGIOutput, (u32, u32)), CaptureError> {
        let factory: IDXGIFactory1 = unsafe { CreateDXGIFactory1() }
            .map_err(|e| CaptureError::Other(format!("CreateDXGIFactory1: {e}")))?;
        let mut seen = 0u32;
        let mut adapter_index = 0u32;
        loop {
            let adapter: IDXGIAdapter1 = match unsafe { factory.EnumAdapters1(adapter_index) } {
                Ok(adapter) => adapter,
                Err(_) => return Err(CaptureError::DisplayGone),
            };
            let mut output_index = 0u32;
            while let Ok(output) = unsafe { adapter.EnumOutputs(output_index) } {
                if seen == index {
                    let desc = unsafe { output.GetDesc() }
                        .map_err(|e| CaptureError::Other(format!("IDXGIOutput::GetDesc: {e}")))?;
                    let rect = desc.DesktopCoordinates;
                    return Ok((
                        output,
                        (
                            (rect.right - rect.left) as u32,
                            (rect.bottom - rect.top) as u32,
                        ),
                    ));
                }
                seen += 1;
                output_index += 1;
            }
            adapter_index += 1;
        }
    }

    /// Tries to duplicate output "index": the probe behind preflight and behind learning the session came back.
    fn try_duplicate(
        &self,
        index: u32,
    ) -> Result<(IDXGIOutputDuplication, (u32, u32)), CaptureError> {
        let device = self.device()?;
        let (output, size) = Self::output(index)?;
        let output1: IDXGIOutput1 = output
            .cast()
            .map_err(|e| CaptureError::Other(format!("IDXGIOutput1: {e}")))?;
        match unsafe { output1.DuplicateOutput(device) } {
            Ok(duplication) => Ok((duplication, size)),
            // The secure desktop: the lock screen, a UAC prompt, Ctrl+Alt+Del.
            Err(e) if e.code() == E_ACCESSDENIED => Err(CaptureError::SecureDesktop),
            Err(e) => Err(CaptureError::Other(format!("DuplicateOutput: {e}"))),
        }
    }

    /// (Re)builds the NV12 converter for the capture size.
    fn build_converter(&mut self, config: &CaptureConfig) -> Result<(), CaptureError> {
        let device = self.device()?;
        let context = self.context()?;
        self.converter = Some(Nv12Converter::new(device, context, self.source, config)?);
        Ok(())
    }
}

impl Capture for DxgiCapture {
    fn displays(&mut self) -> Result<Vec<DisplayInfo>, CaptureError> {
        let factory: IDXGIFactory1 = unsafe { CreateDXGIFactory1() }
            .map_err(|e| CaptureError::Other(format!("CreateDXGIFactory1: {e}")))?;
        let mut displays = Vec::new();
        let mut adapter_index = 0u32;
        while let Ok(adapter) = unsafe { factory.EnumAdapters1(adapter_index) } {
            let mut output_index = 0u32;
            while let Ok(output) = unsafe { adapter.EnumOutputs(output_index) } {
                let desc = unsafe { output.GetDesc() }
                    .map_err(|e| CaptureError::Other(format!("IDXGIOutput::GetDesc: {e}")))?;
                let rect = desc.DesktopCoordinates;
                let pixels = (
                    (rect.right - rect.left) as i64,
                    (rect.bottom - rect.top) as i64,
                );
                // A Windows display has no separate "points" in this wire: the tiers scale by pixels.
                displays.push(DisplayInfo {
                    id: displays.len() as i64,
                    points: pixels,
                    pixels,
                    main: displays.is_empty(),
                });
                output_index += 1;
            }
            adapter_index += 1;
        }
        if displays.is_empty() {
            return Err(CaptureError::DisplayGone);
        }
        Ok(displays)
    }

    fn open(&mut self, display: i64, config: &CaptureConfig) -> Result<(), CaptureError> {
        self.close();
        self.config = Some(config.clone());
        let index = if display < 0 { 0 } else { display as u32 };
        match self.try_duplicate(index) {
            Ok((duplication, size)) => {
                self.duplication = Some(duplication);
                self.source = size;
                self.output_index = index;
            }
            Err(e) => {
                if let CaptureError::SecureDesktop = e {
                    self.blocked = Some(plan::LOCKED.to_string());
                }
                return Err(e);
            }
        }
        self.build_converter(config)?;
        self.next_due = Some(Instant::now());
        self.blocked = None;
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
            self.build_converter(config)?;
        }
        Ok(())
    }

    fn next_frame(&mut self, timeout: Duration) -> Result<Option<Frame>, CaptureError> {
        let Some(duplication) = self.duplication.as_ref().cloned() else {
            return Err(CaptureError::Other("not open".to_string()));
        };
        let Some(config) = self.config.clone() else {
            return Err(CaptureError::Other("not open".to_string()));
        };
        let mut info = Default::default();
        let mut resource: Option<IDXGIResource> = None;
        let timeout_ms = timeout.as_millis().min(u32::MAX as u128) as u32;
        match unsafe { duplication.AcquireNextFrame(timeout_ms, &mut info, &mut resource) } {
            Ok(()) => {}
            Err(e) if e.code() == DXGI_ERROR_WAIT_TIMEOUT => return Ok(None),
            Err(e) if e.code() == DXGI_ERROR_ACCESS_LOST || e.code() == DXGI_ERROR_INVALID_CALL => {
                // The desktop switched (lock screen, UAC, a mode change): start over on the next tick.
                self.duplication = None;
                self.converter = None;
                self.blocked = Some(plan::LOCKED.to_string());
                return Ok(None);
            }
            Err(e) if e.code() == DXGI_ERROR_SESSION_DISCONNECTED => {
                self.duplication = None;
                self.converter = None;
                self.blocked = Some(plan::LOGIN_WINDOW.to_string());
                return Ok(None);
            }
            Err(e) => return Err(CaptureError::Other(format!("AcquireNextFrame: {e}"))),
        }

        // The desktop surface is valid only until ReleaseFrame: copy it into a texture of our own first.
        let taken = (|| -> Result<ID3D11Texture2D, CaptureError> {
            let resource = resource.ok_or_else(|| {
                CaptureError::Other("AcquireNextFrame returned no surface".to_string())
            })?;
            let desktop: ID3D11Texture2D = resource
                .cast()
                .map_err(|e| CaptureError::Other(format!("ID3D11Texture2D: {e}")))?;
            let scratch = bgra_texture(self.device()?, self.source.0, self.source.1)?;
            unsafe { self.context()?.CopyResource(&scratch, &desktop) };
            Ok(scratch)
        })();
        unsafe {
            let _ = duplication.ReleaseFrame();
        }
        let scratch = taken?;

        // Pace to the requested frame rate: a picture that arrives early is dropped.
        let now = Instant::now();
        if let Some(due) = self.next_due {
            if now < due {
                return Ok(None);
            }
        }
        let interval = Duration::from_nanos(1_000_000_000u64 / config.fps.max(1) as u64);
        self.next_due = Some(now + interval);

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
        // While capture runs nothing blocks it. While it is blocked, try once to duplicate again: that is how the
        // helper learns the session came back (the tick then sends resumed and starts again).
        if self.blocked.is_none() && self.duplication.is_some() {
            return None;
        }
        if self.blocked.is_some() && self.try_duplicate(self.output_index).is_ok() {
            return None;
        }
        self.blocked.clone()
    }

    fn close(&mut self) {
        self.duplication = None;
        self.converter = None;
        self.config = None;
        self.next_due = None;
    }
}
