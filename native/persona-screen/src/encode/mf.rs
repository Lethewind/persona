//! The Media Foundation hardware encoder: an H.264 (or HEVC) MFT fed NV12 textures straight from the capture backend's
//! D3D11 device (IMFDXGIDeviceManager, so the surface is shared, not copied), in low-latency mode with no frame
//! reordering. Its Annex B output is rewritten as the length-prefixed sample the video wire carries, and the
//! parameter sets go out in the format message.
//!
//! Hardware MFTs are asynchronous transforms (docs: "Asynchronous MFTs"). Two things follow, and both are needed
//! before a single frame goes through:
//!
//! - The transform stays locked (every IMFTransform method answers MF_E_TRANSFORM_ASYNC_LOCKED) until the client sets
//!   MF_TRANSFORM_ASYNC_UNLOCK on its attributes.
//! - It is driven by out-of-band events, not by a poll: it sends METransformNeedInput when it wants a sample and
//!   METransformHaveOutput when a sample is ready, and calling ProcessInput or ProcessOutput at any other time is an
//!   error. The event sink below answers METransformHaveOutput with ProcessOutput on the event's own thread and
//!   forwards METransformNeedInput to the encode loop, which hands over the picture.
//!
//! Windows only: compiled for cfg(windows), type-checked with the x86_64-pc-windows-msvc target and run on a real
//! Windows 11 machine through --bench and --preflight.

use std::mem::ManuallyDrop;
use std::ptr::null_mut;
use std::sync::{mpsc, Arc, Once, OnceLock};
use std::time::{Duration, Instant};

use windows::core::{implement, ComObject, Interface, Ref as CoreRef, GUID};
use windows::Win32::Foundation::VARIANT_BOOL;
use windows::Win32::Graphics::Dxgi::IDXGISurface;
use windows::Win32::Media::MediaFoundation::{
    eAVEncCommonRateControlMode_LowDelayVBR, CODECAPI_AVEncCommonMeanBitRate,
    CODECAPI_AVEncCommonRateControlMode, CODECAPI_AVEncVideoForceKeyFrame,
    CODECAPI_AVLowLatencyMode, ICodecAPI, IMFActivate, IMFAsyncCallback, IMFAsyncCallback_Impl,
    IMFAsyncResult, IMFDXGIDeviceManager, IMFMediaBuffer, IMFMediaEventGenerator, IMFSample,
    IMFTransform, METransformHaveOutput, METransformNeedInput, MFCreateDXGIDeviceManager,
    MFCreateMediaType, MFCreateMemoryBuffer, MFCreateSample, MFCreateVideoSampleFromSurface,
    MFMediaType_Video, MFSampleExtension_CleanPoint, MFStartup, MFTEnumEx, MFVideoFormat_H264,
    MFVideoFormat_HEVC, MFVideoFormat_NV12, MFVideoInterlace_Progressive, MFSTARTUP_LITE,
    MFT_CATEGORY_VIDEO_ENCODER, MFT_ENUM_FLAG_ASYNCMFT, MFT_ENUM_FLAG_HARDWARE,
    MFT_ENUM_FLAG_SORTANDFILTER, MFT_MESSAGE_NOTIFY_BEGIN_STREAMING,
    MFT_MESSAGE_NOTIFY_END_OF_STREAM, MFT_MESSAGE_NOTIFY_START_OF_STREAM,
    MFT_MESSAGE_SET_D3D_MANAGER, MFT_OUTPUT_DATA_BUFFER, MFT_OUTPUT_STREAM_PROVIDES_SAMPLES,
    MFT_REGISTER_TYPE_INFO, MF_MT_AVG_BITRATE, MF_MT_FRAME_RATE, MF_MT_FRAME_SIZE,
    MF_MT_INTERLACE_MODE, MF_MT_MAJOR_TYPE, MF_MT_MPEG2_PROFILE, MF_MT_SUBTYPE, MF_TRANSFORM_ASYNC,
    MF_TRANSFORM_ASYNC_UNLOCK, MF_VERSION,
};
use windows::Win32::System::Variant::{VARIANT, VT_BOOL, VT_I4, VT_UI4};

use super::{EncodeError, EncodeOptions, Encoded, Encoder, EncoderConfig};
use crate::annexb;
use crate::capture::convert::WindowsFrame;
use crate::capture::Frame as Picture;

static STARTED: Once = Once::new();

/// Media Foundation is process-wide; start it once.
fn ensure_started() {
    STARTED.call_once(|| unsafe {
        let _ = MFStartup(MF_VERSION, MFSTARTUP_LITE);
    });
}

fn failed(what: &str, e: windows::core::Error) -> EncodeError {
    EncodeError::Failed(format!("{what}: {e}"))
}

fn pack(high: u32, low: u32) -> u64 {
    ((high as u64) << 32) | low as u64
}

/// A VARIANT carrying a 32-bit value (VT_I4 or VT_UI4) or a bool (VT_BOOL, -1 for true).
fn variant_bool(value: bool) -> VARIANT {
    let mut v = VARIANT::default();
    unsafe {
        let inner = &mut v.Anonymous.Anonymous;
        inner.vt = VT_BOOL;
        inner.Anonymous.boolVal = VARIANT_BOOL(if value { -1 } else { 0 });
    }
    v
}

fn variant_i32(vt: windows::Win32::System::Variant::VARENUM, value: i32) -> VARIANT {
    let mut v = VARIANT::default();
    unsafe {
        let inner = &mut v.Anonymous.Anonymous;
        inner.vt = vt;
        inner.Anonymous.lVal = value;
    }
    v
}

/// What the transform's events tell the encode loop.
enum Message {
    /// The transform wants one input sample.
    NeedInput,
    /// One encoded sample, taken from the transform on the event's own thread.
    Output(IMFSample),
    /// The transform, or taking its output, failed.
    Failed(String),
}

/// The transform's out-of-band events. Media Foundation calls Invoke on its own thread for each one; the sink answers
/// METransformHaveOutput with ProcessOutput right there (an asynchronous MFT wants that call on the event) and passes
/// METransformNeedInput on, then asks for the next event.
#[implement(IMFAsyncCallback)]
struct EventSink {
    generator: IMFMediaEventGenerator,
    transform: IMFTransform,
    /// This sink's own callback, set once it exists, so Invoke can ask for the next event.
    callback: Arc<OnceLock<IMFAsyncCallback>>,
    messages: mpsc::Sender<Message>,
    /// Whether the transform allocates its output samples itself.
    provides_samples: bool,
    output_size: u32,
}

fn take_output(
    transform: &IMFTransform,
    provides_samples: bool,
    output_size: u32,
) -> Result<Option<IMFSample>, String> {
    let mut buffer = MFT_OUTPUT_DATA_BUFFER {
        dwStreamID: 0,
        pSample: ManuallyDrop::new(None),
        dwStatus: 0,
        pEvents: ManuallyDrop::new(None),
    };
    if !provides_samples {
        let sample = unsafe { MFCreateSample() }.map_err(|e| format!("MFCreateSample: {e}"))?;
        let media = unsafe { MFCreateMemoryBuffer(output_size.max(1)) }
            .map_err(|e| format!("MFCreateMemoryBuffer: {e}"))?;
        unsafe { sample.AddBuffer(&media) }.map_err(|e| format!("AddBuffer: {e}"))?;
        *buffer.pSample = Some(sample);
    }
    let mut status: u32 = 0;
    unsafe { transform.ProcessOutput(0, std::slice::from_mut(&mut buffer), &mut status) }
        .map_err(|e| format!("ProcessOutput: {e}"))?;
    Ok(unsafe { ManuallyDrop::take(&mut buffer.pSample) })
}

impl IMFAsyncCallback_Impl for EventSink_Impl {
    fn GetParameters(&self, _flags: *mut u32, _queue: *mut u32) -> windows::core::Result<()> {
        Ok(())
    }

    fn Invoke(&self, result: CoreRef<IMFAsyncResult>) -> windows::core::Result<()> {
        let event = unsafe { self.generator.EndGetEvent(result.ok()?) }?;
        let kind = unsafe { event.GetType() }.unwrap_or(0);
        if kind == METransformNeedInput.0 as u32 {
            let _ = self.messages.send(Message::NeedInput);
        } else if kind == METransformHaveOutput.0 as u32 {
            match take_output(&self.transform, self.provides_samples, self.output_size) {
                Ok(Some(sample)) => {
                    let _ = self.messages.send(Message::Output(sample));
                }
                // No sample for this event: the encoder dropped the frame (over budget). The loop keeps going.
                Ok(None) => {}
                Err(e) => {
                    let _ = self.messages.send(Message::Failed(e));
                }
            }
        }
        if let Some(callback) = self.callback.get() {
            unsafe {
                self.generator
                    .BeginGetEvent(callback, None::<&windows::core::IUnknown>)
            }?;
        }
        Ok(())
    }
}

pub struct MfEncoder {
    available: Vec<String>,
    transform: Option<IMFTransform>,
    /// The transform's event generator and this encoder's event sink, both kept alive while it streams.
    generator: Option<IMFMediaEventGenerator>,
    sink: Option<IMFAsyncCallback>,
    messages: Option<mpsc::Receiver<Message>>,
    streaming: bool,
    config: Option<EncoderConfig>,
    hevc: bool,
    parameter_sets: Vec<Vec<u8>>,
    frame_index: u64,
}

// The source is used from one pump thread at a time, behind the session's mutex; Media Foundation calls the event sink
// on its own threads, which is what it is for.
unsafe impl Send for MfEncoder {}

impl MfEncoder {
    /// The codecs a hardware encoder offers here, best first (HEVC Main, then H.264 High).
    pub fn available() -> Vec<String> {
        ensure_started();
        let mut codecs = Vec::new();
        for (name, hevc) in [("hevc", true), ("h264", false)] {
            if !Self::activates(hevc).is_empty() {
                codecs.push(name.to_string());
            }
        }
        codecs
    }

    pub fn new() -> Result<Self, EncodeError> {
        let available = Self::available();
        if available.is_empty() {
            return Err(EncodeError::Unsupported(
                "no hardware video encoder".to_string(),
            ));
        }
        Ok(Self {
            available,
            transform: None,
            generator: None,
            sink: None,
            messages: None,
            streaming: false,
            config: None,
            hevc: false,
            parameter_sets: Vec::new(),
            frame_index: 0,
        })
    }

    /// The hardware encoder activations for a codec, best first as Media Foundation orders them.
    fn activates(hevc: bool) -> Vec<IMFActivate> {
        let input = MFT_REGISTER_TYPE_INFO {
            guidMajorType: MFMediaType_Video,
            guidSubtype: MFVideoFormat_NV12,
        };
        let output = MFT_REGISTER_TYPE_INFO {
            guidMajorType: MFMediaType_Video,
            guidSubtype: if hevc {
                MFVideoFormat_HEVC
            } else {
                MFVideoFormat_H264
            },
        };
        let mut activates: *mut Option<IMFActivate> = null_mut();
        let mut count: u32 = 0;
        // Hardware encoders register as asynchronous transforms.
        let flags = MFT_ENUM_FLAG_HARDWARE | MFT_ENUM_FLAG_ASYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER;
        let ok = unsafe {
            MFTEnumEx(
                MFT_CATEGORY_VIDEO_ENCODER,
                flags,
                Some(&input),
                Some(&output),
                &mut activates,
                &mut count,
            )
        };
        if ok.is_err() || activates.is_null() {
            return Vec::new();
        }
        let found = unsafe { std::slice::from_raw_parts(activates, count as usize) }
            .iter()
            .filter_map(|a| a.clone())
            .collect();
        unsafe { windows::Win32::System::Com::CoTaskMemFree(Some(activates as *const _)) };
        found
    }

    /// Activates the first hardware encoder for the codec that takes this size and rate.
    fn activate(hevc: bool, config: &EncoderConfig) -> Result<IMFTransform, EncodeError> {
        let mut last: Option<EncodeError> = None;
        for activate in Self::activates(hevc) {
            let transform: IMFTransform = match unsafe { activate.ActivateObject::<IMFTransform>() }
            {
                Ok(transform) => transform,
                Err(e) => {
                    last = Some(failed("ActivateObject", e));
                    continue;
                }
            };
            match Self::configure_transform(&transform, hevc, config) {
                Ok(()) => return Ok(transform),
                Err(e) => {
                    eprintln!("persona-screen: a hardware encoder refused the stream: {e:?}");
                    last = Some(e);
                }
            }
        }
        Err(last.unwrap_or_else(|| {
            EncodeError::Unsupported(if hevc { "hevc" } else { "h264" }.to_string())
        }))
    }

    fn configure_transform(
        transform: &IMFTransform,
        hevc: bool,
        config: &EncoderConfig,
    ) -> Result<(), EncodeError> {
        // An asynchronous transform stays locked until the client unlocks it on its attribute store.
        let attributes = unsafe { transform.GetAttributes() }
            .map_err(|e| failed("IMFTransform::GetAttributes", e))?;
        if unsafe { attributes.GetUINT32(&MF_TRANSFORM_ASYNC) }.unwrap_or(0) != 0 {
            unsafe { attributes.SetUINT32(&MF_TRANSFORM_ASYNC_UNLOCK, 1) }
                .map_err(|e| failed("MF_TRANSFORM_ASYNC_UNLOCK", e))?;
        }
        let subtype = if hevc {
            MFVideoFormat_HEVC
        } else {
            MFVideoFormat_H264
        };
        let profile: u32 = if hevc { 1 } else { 100 }; // eAVEncHEVProfile_Main, eAVEncH264VProfile_High
        let output = unsafe { MFCreateMediaType() }.map_err(|e| failed("MFCreateMediaType", e))?;
        unsafe {
            output
                .SetGUID(&MF_MT_MAJOR_TYPE, &MFMediaType_Video)
                .map_err(|e| failed("output major", e))?;
            output
                .SetGUID(&MF_MT_SUBTYPE, &subtype)
                .map_err(|e| failed("output subtype", e))?;
            output
                .SetUINT64(&MF_MT_FRAME_SIZE, pack(config.width, config.height))
                .map_err(|e| failed("output size", e))?;
            output
                .SetUINT64(&MF_MT_FRAME_RATE, pack(config.fps.max(1), 1))
                .map_err(|e| failed("output rate", e))?;
            output
                .SetUINT32(&MF_MT_AVG_BITRATE, (config.kbps.max(1) * 1000) as u32)
                .map_err(|e| failed("output bitrate", e))?;
            let _ = output.SetUINT32(&MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive.0 as u32);
            // The profile is a preference: an encoder that will not take it keeps its default.
            let _ = output.SetUINT32(&MF_MT_MPEG2_PROFILE, profile);
            if transform.SetOutputType(0, &output, 0).is_err() {
                let _ = output.DeleteItem(&MF_MT_MPEG2_PROFILE);
                transform
                    .SetOutputType(0, &output, 0)
                    .map_err(|e| failed("SetOutputType", e))?;
            }
        }
        let input = unsafe { MFCreateMediaType() }.map_err(|e| failed("MFCreateMediaType", e))?;
        unsafe {
            input
                .SetGUID(&MF_MT_MAJOR_TYPE, &MFMediaType_Video)
                .map_err(|e| failed("input major", e))?;
            input
                .SetGUID(&MF_MT_SUBTYPE, &MFVideoFormat_NV12)
                .map_err(|e| failed("input subtype", e))?;
            input
                .SetUINT64(&MF_MT_FRAME_SIZE, pack(config.width, config.height))
                .map_err(|e| failed("input size", e))?;
            input
                .SetUINT64(&MF_MT_FRAME_RATE, pack(config.fps.max(1), 1))
                .map_err(|e| failed("input rate", e))?;
            let _ = input.SetUINT32(&MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive.0 as u32);
            transform
                .SetInputType(0, &input, 0)
                .map_err(|e| failed("SetInputType", e))?;
        }
        // Low latency: low-delay rate control and no frame held back. Both are what keeps a frame's encode in single
        // digit milliseconds; an encoder that refuses one keeps its default.
        if let Ok(api) = transform.cast::<ICodecAPI>() {
            Self::set(&api, &CODECAPI_AVLowLatencyMode, variant_bool(true));
            Self::set(
                &api,
                &CODECAPI_AVEncCommonRateControlMode,
                variant_i32(VT_I4, eAVEncCommonRateControlMode_LowDelayVBR.0),
            );
        }
        Ok(())
    }

    fn set(api: &ICodecAPI, key: &GUID, value: VARIANT) {
        unsafe {
            let _ = api.SetValue(key, &value);
        }
    }

    fn set_mean_bitrate(&self, kbps: i64) {
        if let Some(transform) = &self.transform {
            if let Ok(api) = transform.cast::<ICodecAPI>() {
                Self::set(
                    &api,
                    &CODECAPI_AVEncCommonMeanBitRate,
                    variant_i32(VT_UI4, (kbps.max(1) * 1000) as i32),
                );
            }
        }
    }

    /// Hands the encoder the capture backend's D3D11 device and starts it: the device manager, then the event sink,
    /// then the stream. Done on the first picture, the first thing that carries a device.
    fn start_streaming(&mut self, frame: &WindowsFrame) -> Result<(), EncodeError> {
        let Some(transform) = self.transform.as_ref() else {
            return Err(EncodeError::Failed("not configured".to_string()));
        };
        let mut token: u32 = 0;
        let mut manager: Option<IMFDXGIDeviceManager> = None;
        unsafe {
            MFCreateDXGIDeviceManager(&mut token, &mut manager)
                .map_err(|e| failed("MFCreateDXGIDeviceManager", e))?;
            let manager =
                manager.ok_or_else(|| EncodeError::Failed("no device manager".to_string()))?;
            manager
                .ResetDevice(&frame.device, token)
                .map_err(|e| failed("ResetDevice", e))?;
            let unknown = manager
                .cast::<windows::core::IUnknown>()
                .map_err(|e| failed("IUnknown", e))?;
            transform
                .ProcessMessage(MFT_MESSAGE_SET_D3D_MANAGER, unknown.as_raw() as usize)
                .map_err(|e| failed("SET_D3D_MANAGER", e))?;
        }
        let generator: IMFMediaEventGenerator = transform
            .cast()
            .map_err(|e| failed("IMFMediaEventGenerator (an asynchronous transform)", e))?;
        let info = unsafe { transform.GetOutputStreamInfo(0) }
            .map_err(|e| failed("GetOutputStreamInfo", e))?;
        let provides_samples = info.dwFlags & MFT_OUTPUT_STREAM_PROVIDES_SAMPLES.0 as u32 != 0;
        let (tx, rx) = mpsc::channel();
        // The Arc is the sink's reference to its own callback: filled once, before the first event is requested, then
        // read on Media Foundation's event threads. It is never sent anywhere by itself (MfEncoder's Send is declared
        // on the type).
        #[allow(clippy::arc_with_non_send_sync)]
        let cell: Arc<OnceLock<IMFAsyncCallback>> = Arc::new(OnceLock::new());
        let sink = ComObject::new(EventSink {
            generator: generator.clone(),
            transform: transform.clone(),
            callback: cell.clone(),
            messages: tx,
            provides_samples,
            output_size: info.cbSize,
        });
        let callback: IMFAsyncCallback = sink.to_interface();
        let _ = cell.set(callback.clone());
        unsafe {
            generator
                .BeginGetEvent(&callback, None::<&windows::core::IUnknown>)
                .map_err(|e| failed("BeginGetEvent", e))?;
            transform
                .ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, 0)
                .map_err(|e| failed("BEGIN_STREAMING", e))?;
            transform
                .ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0)
                .map_err(|e| failed("START_OF_STREAM", e))?;
        }
        self.generator = Some(generator);
        self.sink = Some(callback);
        self.messages = Some(rx);
        self.streaming = true;
        Ok(())
    }

    fn sample_bytes(sample: &IMFSample) -> Result<Vec<u8>, EncodeError> {
        let buffer: IMFMediaBuffer = unsafe { sample.ConvertToContiguousBuffer() }
            .map_err(|e| failed("ConvertToContiguousBuffer", e))?;
        let mut data: *mut u8 = null_mut();
        let mut max_len: u32 = 0;
        let mut current: u32 = 0;
        unsafe {
            buffer
                .Lock(&mut data, Some(&mut max_len), Some(&mut current))
                .map_err(|e| failed("Lock", e))?;
            let bytes = if data.is_null() {
                Vec::new()
            } else {
                std::slice::from_raw_parts(data, current as usize).to_vec()
            };
            let _ = buffer.Unlock();
            Ok(bytes)
        }
    }

    /// The encoded sample: length-prefixed NAL units without the parameter sets (they travel in the format message).
    fn decode(&mut self, sample: &IMFSample) -> Result<Encoded, EncodeError> {
        let bytes = Self::sample_bytes(sample)?;
        if bytes.is_empty() {
            return Err(EncodeError::Failed(
                "the encoder returned an empty sample".to_string(),
            ));
        }
        let nals = annexb::split(&bytes);
        let sets = annexb::parameter_sets(&nals, self.hevc);
        if !sets.is_empty() && sets != self.parameter_sets {
            self.parameter_sets = sets;
        }
        let clean_point = unsafe { sample.GetUINT32(&MFSampleExtension_CleanPoint) }
            .map(|v| v != 0)
            .unwrap_or(false);
        Ok(Encoded {
            keyframe: clean_point || annexb::has_idr(&nals, self.hevc),
            sample: annexb::frame_sample(&nals, self.hevc),
            parameter_sets: self.parameter_sets.clone(),
        })
    }
}

impl Encoder for MfEncoder {
    fn configure(&mut self, config: &EncoderConfig) -> Result<(), EncodeError> {
        ensure_started();
        if !self.available.iter().any(|c| c == &config.codec) {
            return Err(EncodeError::Unsupported(config.codec.clone()));
        }
        let hevc = config.codec == "hevc";
        let transform = Self::activate(hevc, config)?;
        self.transform = Some(transform);
        self.generator = None;
        self.sink = None;
        self.messages = None;
        self.streaming = false;
        self.hevc = hevc;
        self.config = Some(config.clone());
        self.parameter_sets.clear();
        self.frame_index = 0;
        Ok(())
    }

    fn set_bitrate(&mut self, kbps: i64) -> Result<(), EncodeError> {
        if let Some(config) = self.config.as_mut() {
            config.kbps = kbps;
        }
        self.set_mean_bitrate(kbps);
        Ok(())
    }

    fn encode(
        &mut self,
        picture: &Picture,
        options: &EncodeOptions,
    ) -> Result<Encoded, EncodeError> {
        let frame = picture
            .payload
            .downcast_ref::<WindowsFrame>()
            .ok_or_else(|| {
                EncodeError::Failed("the picture is not a Windows capture frame".to_string())
            })?;
        let Some(transform) = self.transform.clone() else {
            return Err(EncodeError::Failed("not configured".to_string()));
        };
        let Some(config) = self.config.clone() else {
            return Err(EncodeError::Failed("not configured".to_string()));
        };
        if !self.streaming {
            self.start_streaming(frame)?;
        }
        let Some(messages) = self.messages.as_ref() else {
            return Err(EncodeError::Failed(
                "the encoder's event sink is gone".to_string(),
            ));
        };
        if let Ok(api) = transform.cast::<ICodecAPI>() {
            if options.force_keyframe {
                Self::set(&api, &CODECAPI_AVEncVideoForceKeyFrame, variant_bool(true));
            }
            if let Some(kbps) = options.kbps {
                Self::set(
                    &api,
                    &CODECAPI_AVEncCommonMeanBitRate,
                    variant_i32(VT_UI4, (kbps.max(1) * 1000) as i32),
                );
            }
        }

        let surface: IDXGISurface = frame
            .texture
            .cast()
            .map_err(|e| failed("IDXGISurface", e))?;
        let sample: IMFSample = unsafe { MFCreateVideoSampleFromSurface(&surface) }
            .map_err(|e| failed("MFCreateVideoSampleFromSurface", e))?;
        let ticks = 10_000_000u64 / config.fps.max(1) as u64;
        let time = (self.frame_index * ticks) as i64;
        self.frame_index += 1;
        unsafe {
            sample
                .SetSampleTime(time)
                .map_err(|e| failed("SetSampleTime", e))?;
            sample
                .SetSampleDuration(ticks as i64)
                .map_err(|e| failed("SetSampleDuration", e))?;
        }

        // The transform asks for input (METransformNeedInput) and announces output (METransformHaveOutput); the sink
        // takes each output on the event's thread. Hand over the one picture when it asks, then wait for the sample.
        let mut fed = false;
        let deadline = Instant::now() + Duration::from_millis(1000);
        let encoded = loop {
            let remaining = deadline.saturating_duration_since(Instant::now());
            if remaining.is_zero() {
                break Err(EncodeError::Failed(
                    "the encoder did not answer in time".to_string(),
                ));
            }
            match messages.recv_timeout(remaining) {
                Ok(Message::NeedInput) => {
                    if !fed {
                        unsafe { transform.ProcessInput(0, &sample, 0) }
                            .map_err(|e| failed("ProcessInput", e))?;
                        fed = true;
                    }
                }
                Ok(Message::Output(sample)) => break self.decode(&sample),
                Ok(Message::Failed(e)) => break Err(EncodeError::Failed(e)),
                Err(mpsc::RecvTimeoutError::Timeout) => {
                    break Err(EncodeError::Failed(
                        "the encoder did not answer in time".to_string(),
                    ))
                }
                Err(mpsc::RecvTimeoutError::Disconnected) => {
                    break Err(EncodeError::Failed(
                        "the encoder's event sink stopped".to_string(),
                    ))
                }
            }
        };
        // A per-picture bitrate (an idle refinement pass) ends with the picture.
        if options.kbps.is_some() {
            self.set_mean_bitrate(config.kbps);
        }
        encoded
    }

    fn codecs(&self) -> Vec<String> {
        self.available.clone()
    }

    fn close(&mut self) {
        if let Some(transform) = self.transform.take() {
            if self.streaming {
                unsafe {
                    let _ = transform.ProcessMessage(MFT_MESSAGE_NOTIFY_END_OF_STREAM, 0);
                }
            }
        }
        self.generator = None;
        self.sink = None;
        self.messages = None;
        self.streaming = false;
        self.config = None;
        self.parameter_sets.clear();
    }
}
