//! BGRA to NV12 on the GPU: the D3D11 video processor scales a captured picture to the encoder's size and converts
//! it to NV12, which the Media Foundation encoder takes as its input surface. Shared by the capture backends, so a
//! backend only has to hand over one BGRA texture and no pixel crosses to the CPU again.
//!
//! Windows only.

use std::mem::ManuallyDrop;

use windows::core::Interface;
use windows::Win32::Foundation::{HMODULE, TRUE};
use windows::Win32::Graphics::Direct3D::{
    D3D_DRIVER_TYPE_HARDWARE, D3D_FEATURE_LEVEL, D3D_FEATURE_LEVEL_11_0, D3D_FEATURE_LEVEL_11_1,
};
use windows::Win32::Graphics::Direct3D11::{
    D3D11CreateDevice, ID3D11Device, ID3D11DeviceContext, ID3D11Texture2D, ID3D11VideoContext,
    ID3D11VideoDevice, ID3D11VideoProcessor, ID3D11VideoProcessorEnumerator,
    D3D11_BIND_RENDER_TARGET, D3D11_BIND_SHADER_RESOURCE, D3D11_CREATE_DEVICE_BGRA_SUPPORT,
    D3D11_CREATE_DEVICE_VIDEO_SUPPORT, D3D11_SDK_VERSION, D3D11_TEX2D_VPIV, D3D11_TEX2D_VPOV,
    D3D11_TEXTURE2D_DESC, D3D11_USAGE_DEFAULT, D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE,
    D3D11_VIDEO_PROCESSOR_CONTENT_DESC, D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC,
    D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC_0, D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC,
    D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC_0, D3D11_VIDEO_PROCESSOR_STREAM,
    D3D11_VIDEO_USAGE_OPTIMAL_QUALITY, D3D11_VPIV_DIMENSION_TEXTURE2D,
    D3D11_VPOV_DIMENSION_TEXTURE2D,
};
use windows::Win32::Graphics::Dxgi::Common::{
    DXGI_FORMAT, DXGI_FORMAT_B8G8R8A8_UNORM, DXGI_FORMAT_NV12, DXGI_RATIONAL, DXGI_SAMPLE_DESC,
};

use super::{CaptureConfig, CaptureError};

/// One captured picture: the capture backend's BGRA texture scaled to the encoder's size and converted to NV12, on
/// the device the encoder shares with it.
pub struct WindowsFrame {
    pub texture: ID3D11Texture2D,
    pub device: ID3D11Device,
}

// The frame travels to the encoder inside a Box<dyn Any + Send>. D3D11 devices and textures are free-threaded, and the
// session hands the whole source to one mutex-guarded pump thread at a time.
unsafe impl Send for WindowsFrame {}

/// The D3D11 device every backend and the encoder share.
pub fn create_device() -> Result<(ID3D11Device, ID3D11DeviceContext), CaptureError> {
    let mut device: Option<ID3D11Device> = None;
    let mut context: Option<ID3D11DeviceContext> = None;
    let mut level = D3D_FEATURE_LEVEL::default();
    let levels = [D3D_FEATURE_LEVEL_11_1, D3D_FEATURE_LEVEL_11_0];
    unsafe {
        D3D11CreateDevice(
            None,
            D3D_DRIVER_TYPE_HARDWARE,
            HMODULE::default(),
            D3D11_CREATE_DEVICE_BGRA_SUPPORT | D3D11_CREATE_DEVICE_VIDEO_SUPPORT,
            Some(&levels),
            D3D11_SDK_VERSION,
            Some(&mut device),
            Some(&mut level),
            Some(&mut context),
        )
    }
    .map_err(|e| CaptureError::Other(format!("D3D11CreateDevice: {e}")))?;
    match (device, context) {
        (Some(device), Some(context)) => Ok((device, context)),
        _ => Err(CaptureError::Other(
            "D3D11CreateDevice returned no device".to_string(),
        )),
    }
}

/// A render-target BGRA texture of this size: what the video processor takes as input (an input view needs the
/// D3D11_BIND_RENDER_TARGET flag) and what a capture backend uploads its pixels to.
pub fn bgra_texture(
    device: &ID3D11Device,
    width: u32,
    height: u32,
) -> Result<ID3D11Texture2D, CaptureError> {
    texture(device, width, height, DXGI_FORMAT_B8G8R8A8_UNORM)
}

fn texture(
    device: &ID3D11Device,
    width: u32,
    height: u32,
    format: DXGI_FORMAT,
) -> Result<ID3D11Texture2D, CaptureError> {
    let desc = D3D11_TEXTURE2D_DESC {
        Width: width,
        Height: height,
        MipLevels: 1,
        ArraySize: 1,
        Format: format,
        SampleDesc: DXGI_SAMPLE_DESC {
            Count: 1,
            Quality: 0,
        },
        Usage: D3D11_USAGE_DEFAULT,
        BindFlags: (D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE).0 as u32,
        CPUAccessFlags: 0,
        MiscFlags: 0,
    };
    let mut texture: Option<ID3D11Texture2D> = None;
    unsafe { device.CreateTexture2D(&desc, None, Some(&mut texture)) }
        .map_err(|e| CaptureError::Other(format!("CreateTexture2D: {e}")))?;
    texture.ok_or_else(|| CaptureError::Other("CreateTexture2D returned nothing".to_string()))
}

/// Scales a BGRA picture of `source` pixels to the capture size and converts it to NV12, both on the GPU.
pub struct Nv12Converter {
    device: ID3D11Device,
    video_device: ID3D11VideoDevice,
    video_context: ID3D11VideoContext,
    processor: ID3D11VideoProcessor,
    enumerator: ID3D11VideoProcessorEnumerator,
    config: CaptureConfig,
}

impl Nv12Converter {
    pub fn new(
        device: &ID3D11Device,
        context: &ID3D11DeviceContext,
        source: (u32, u32),
        config: &CaptureConfig,
    ) -> Result<Self, CaptureError> {
        let video_device: ID3D11VideoDevice = device
            .cast()
            .map_err(|e| CaptureError::Other(format!("ID3D11VideoDevice: {e}")))?;
        let video_context: ID3D11VideoContext = context
            .cast()
            .map_err(|e| CaptureError::Other(format!("ID3D11VideoContext: {e}")))?;
        let content = D3D11_VIDEO_PROCESSOR_CONTENT_DESC {
            InputFrameFormat: D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE,
            InputFrameRate: DXGI_RATIONAL {
                Numerator: 60,
                Denominator: 1,
            },
            InputWidth: source.0,
            InputHeight: source.1,
            OutputFrameRate: DXGI_RATIONAL {
                Numerator: config.fps.max(1),
                Denominator: 1,
            },
            OutputWidth: config.width,
            OutputHeight: config.height,
            Usage: D3D11_VIDEO_USAGE_OPTIMAL_QUALITY,
        };
        let enumerator: ID3D11VideoProcessorEnumerator =
            unsafe { video_device.CreateVideoProcessorEnumerator(&content) }
                .map_err(|e| CaptureError::Other(format!("CreateVideoProcessorEnumerator: {e}")))?;
        let processor: ID3D11VideoProcessor =
            unsafe { video_device.CreateVideoProcessor(&enumerator, 0) }
                .map_err(|e| CaptureError::Other(format!("CreateVideoProcessor: {e}")))?;
        Ok(Self {
            device: device.clone(),
            video_device,
            video_context,
            processor,
            enumerator,
            config: config.clone(),
        })
    }

    /// The picture as NV12 at the capture size.
    pub fn convert(&self, bgra: &ID3D11Texture2D) -> Result<ID3D11Texture2D, CaptureError> {
        let input_desc = D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC {
            FourCC: 0,
            ViewDimension: D3D11_VPIV_DIMENSION_TEXTURE2D,
            Anonymous: D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC_0 {
                Texture2D: D3D11_TEX2D_VPIV {
                    MipSlice: 0,
                    ArraySlice: 0,
                },
            },
        };
        let mut input_view = None;
        unsafe {
            self.video_device.CreateVideoProcessorInputView(
                bgra,
                &self.enumerator,
                &input_desc,
                Some(&mut input_view),
            )
        }
        .map_err(|e| CaptureError::Other(format!("CreateVideoProcessorInputView: {e}")))?;

        let output_texture = texture(
            &self.device,
            self.config.width,
            self.config.height,
            DXGI_FORMAT_NV12,
        )?;
        let output_desc = D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC {
            ViewDimension: D3D11_VPOV_DIMENSION_TEXTURE2D,
            Anonymous: D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC_0 {
                Texture2D: D3D11_TEX2D_VPOV { MipSlice: 0 },
            },
        };
        let mut output_view = None;
        unsafe {
            self.video_device.CreateVideoProcessorOutputView(
                &output_texture,
                &self.enumerator,
                &output_desc,
                Some(&mut output_view),
            )
        }
        .map_err(|e| CaptureError::Other(format!("CreateVideoProcessorOutputView: {e}")))?;
        let (Some(input_view), Some(output_view)) = (input_view, output_view) else {
            return Err(CaptureError::Other("no video processor view".to_string()));
        };

        let stream = D3D11_VIDEO_PROCESSOR_STREAM {
            Enable: TRUE,
            pInputSurface: ManuallyDrop::new(Some(input_view)),
            ..Default::default()
        };
        unsafe {
            self.video_context
                .VideoProcessorBlt(&self.processor, &output_view, 0, &[stream])
        }
        .map_err(|e| CaptureError::Other(format!("VideoProcessorBlt: {e}")))?;
        Ok(output_texture)
    }
}
