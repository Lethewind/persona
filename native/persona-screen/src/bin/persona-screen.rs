//! persona-screen: the capture-and-encode helper for the live-screen video channel. The node starts it with a
//! loopback address and a one-time token; it connects, says the token as its first line, then carries the video wire
//! (spec/fixtures/screen-video) until the node closes the stream.
//!
//! On Windows it captures with DXGI desktop duplication (Windows.Graphics.Capture, then GDI, where a desktop has no
//! DXGI output) and encodes with Media Foundation. --fake drives the same wire over the synthetic backends, which
//! is how the node's side is exercised without a GPU.

use std::io::{Read, Write};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use persona_screen::args::{self, Endpoint, Mode};
use persona_screen::capture::SyntheticCapture;
use persona_screen::encode::FakeEncoder;
use persona_screen::session::LiveSource;
use persona_screen::source::{dispatch, Emitter, ScreenSource, UnavailableSource};
use persona_screen::wire::{Message, Parser};

#[cfg(windows)]
type WindowHandle = windows::Win32::Foundation::HWND;
#[cfg(not(windows))]
type WindowHandle = ();

fn main() {
    let argv: Vec<String> = std::env::args().skip(1).collect();
    std::process::exit(run(&argv));
}

fn run(argv: &[String]) -> i32 {
    let parsed = match args::parse(argv) {
        Ok(parsed) => parsed,
        Err(e) => {
            warn(&format!("bad arguments: {e}"));
            return 2;
        }
    };
    match parsed.mode {
        Mode::Preflight => preflight(parsed.fake),
        Mode::Diagnose => diagnose(parsed.fake),
        Mode::Bench { seconds } => bench(
            parsed.fake,
            parsed.display,
            seconds,
            parsed.codec.as_deref(),
            parsed.window,
        ),
        Mode::Version => {
            println!(
                "persona-screen {} (wire {})",
                env!("CARGO_PKG_VERSION"),
                persona_screen::wire::PROTOCOL_VERSION
            );
            0
        }
        Mode::Stream { endpoint, token } => match run_stream(endpoint, &token, parsed.fake) {
            Ok(()) => 0,
            Err(e) => {
                warn(&format!("stream ended: {e}"));
                1
            }
        },
    }
}

/// --diagnose: this machine's capture adapters and outputs, and what duplicating each one answers.
fn diagnose(fake: bool) -> i32 {
    if fake {
        println!("diagnose: synthetic capture (--fake)");
        return 0;
    }
    #[cfg(windows)]
    {
        for line in persona_screen::capture::WindowsCapture::diagnose() {
            println!("diagnose: {line}");
        }
        0
    }
    #[cfg(not(windows))]
    {
        println!("diagnose: capture here is the synthetic backend; run with --fake");
        0
    }
}

/// --preflight: whether capture works and which codecs encode. The node reports these as screen_video.permission and
/// screen_video.codecs.
fn preflight(fake: bool) -> i32 {
    if fake {
        println!("screen_recording: granted");
        println!("codecs: hevc,h264");
        return 0;
    }
    #[cfg(windows)]
    {
        let capture_ok = persona_screen::capture::WindowsCapture::probe();
        let codecs = persona_screen::encode::mf::MfEncoder::available();
        println!(
            "screen_recording: {}",
            if capture_ok { "granted" } else { "missing" }
        );
        println!("codecs: {}", codecs.join(","));
        if capture_ok {
            0
        } else {
            1
        }
    }
    #[cfg(not(windows))]
    {
        println!("screen_recording: missing");
        println!("codecs: h264");
        1
    }
}

/// --bench: capture and encode for a while on this machine and print what happened. Exit 0 when frames went out
/// and capture did not pause; 1 otherwise (so it is usable as a smoke test).
fn bench(fake: bool, display: Option<i64>, seconds: u64, codec: Option<&str>, window: bool) -> i32 {
    let (emitter, sink) = persona_screen::source::channel();
    #[cfg(not(windows))]
    let _ = window;
    #[cfg(windows)]
    let animation = if window && !fake {
        animated_window()
    } else {
        None
    };
    #[cfg(windows)]
    let window_handle = animation.as_ref().map(|(handle, _, _)| *handle);
    #[cfg(not(windows))]
    let window_handle: Option<WindowHandle> = None;
    let summary = persona_screen::bench::run(
        make_source(fake, window_handle, emitter),
        sink,
        seconds,
        display,
        codec,
    );
    #[cfg(windows)]
    if let Some((_, stop, thread)) = animation {
        stop.store(true, Ordering::Relaxed);
        let _ = thread.join();
    }
    let size = summary
        .size
        .map(|(w, h)| format!("{w}x{h}"))
        .unwrap_or_else(|| "none".to_string());
    println!(
        "bench: codec={} size={}",
        summary.codec.as_deref().unwrap_or("none"),
        size
    );
    println!(
        "bench: frames={} keyframes={} fps={} bytes={} avg_kbps={}",
        summary.frames,
        summary.keyframes,
        summary.fps(),
        summary.bytes,
        summary.kbps()
    );
    println!(
        "bench: frame_ms={:?} encode_ms={:?}",
        summary.frame_ms, summary.encode_ms
    );
    println!(
        "bench: paused={}",
        summary.paused.as_deref().unwrap_or("none")
    );
    if summary.frames > 0 && summary.paused.is_none() {
        0
    } else {
        1
    }
}

/// --bench --window: a window of the helper's own with a bright rectangle moving across a changing background, so the
/// capture has a surface whose content really changes even on a desktop with no display attached. It reads a pixel
/// back after each paint, to say whether the drawing landed on the window. Diagnostics only.
#[cfg(windows)]
fn animated_window() -> Option<(WindowHandle, Arc<AtomicBool>, std::thread::JoinHandle<()>)> {
    use windows::core::HSTRING;
    use windows::Win32::Foundation::{COLORREF, HWND, RECT};
    use windows::Win32::Graphics::Gdi::{
        CreateSolidBrush, DeleteObject, FillRect, GetDC, GetPixel, ReleaseDC, HBRUSH, HGDIOBJ,
    };
    use windows::Win32::UI::WindowsAndMessaging::{
        CreateWindowExW, DestroyWindow, ShowWindow, SW_SHOW, WINDOW_EX_STYLE, WINDOW_STYLE,
        WS_POPUP, WS_VISIBLE,
    };
    let class = HSTRING::from("STATIC");
    let title = HSTRING::from("persona-screen bench");
    let window = match unsafe {
        CreateWindowExW(
            WINDOW_EX_STYLE(0),
            &class,
            &title,
            WINDOW_STYLE(WS_POPUP.0 | WS_VISIBLE.0),
            0,
            0,
            1280,
            720,
            None,
            None,
            None,
            None,
        )
    } {
        Ok(window) => window,
        Err(e) => {
            eprintln!("persona-screen: --window: CreateWindowExW: {e}");
            return None;
        }
    };
    unsafe {
        let _ = ShowWindow(window, SW_SHOW);
    }
    eprintln!(
        "persona-screen: --window: created window {:#x}",
        window.0 as usize
    );
    let stop = Arc::new(AtomicBool::new(false));
    let thread_stop = stop.clone();
    // A window handle is a raw pointer, which a thread may not take with it; it stays valid for the life of the bench.
    let handle = window.0 as usize;
    let thread = std::thread::spawn(move || {
        let window = HWND(handle as *mut std::ffi::c_void);
        let dc = unsafe { GetDC(Some(window)) };
        if dc.0.is_null() {
            eprintln!("persona-screen: --window: GetDC failed, not animating");
        } else {
            let backdrops = [COLORREF(0x0030_2010), COLORREF(0x0010_2030)];
            let brushes: Vec<HBRUSH> = backdrops
                .iter()
                .map(|c| unsafe { CreateSolidBrush(*c) })
                .collect();
            let marker = COLORREF(0x0040_80FF);
            let mark = unsafe { CreateSolidBrush(marker) };
            let (mut x, mut painted, mut failed, mut readback) = (0i32, 0u32, 0u32, 0u32);
            while !thread_stop.load(Ordering::Relaxed) {
                let full = RECT {
                    left: 0,
                    top: 0,
                    right: 1280,
                    bottom: 720,
                };
                let rect = RECT {
                    left: x,
                    top: 60,
                    right: x + 160,
                    bottom: 220,
                };
                let backdrop = brushes[(painted as usize) % brushes.len()];
                if unsafe { FillRect(dc, &full, backdrop) } == 0
                    || unsafe { FillRect(dc, &rect, mark) } == 0
                {
                    failed += 1;
                }
                if unsafe { GetPixel(dc, x + 80, 140) } == marker {
                    readback += 1;
                }
                painted += 1;
                x = (x + 24) % 1100;
                std::thread::sleep(Duration::from_millis(40));
            }
            eprintln!(
                "persona-screen: --window: painted {painted} times, fill failed {failed}, readback matched {readback}"
            );
            unsafe {
                for brush in brushes {
                    let _ = DeleteObject(HGDIOBJ(brush.0));
                }
                let _ = DeleteObject(HGDIOBJ(mark.0));
                let _ = ReleaseDC(Some(window), dc);
            }
        }
        unsafe {
            let _ = DestroyWindow(window);
        }
    });
    Some((window, stop, thread))
}

fn make_source(
    fake: bool,
    window: Option<WindowHandle>,
    emitter: Emitter,
) -> Box<dyn ScreenSource + Send> {
    if fake {
        return Box::new(LiveSource::new(
            SyntheticCapture::new(),
            FakeEncoder::default(),
            emitter,
        ));
    }
    #[cfg(windows)]
    {
        let capture = match window {
            Some(handle) => {
                eprintln!("persona-screen: --window: capturing the helper's own animated window");
                persona_screen::capture::WindowsCapture::window(handle)
            }
            None => persona_screen::capture::WindowsCapture::new(),
        };
        let encoder = persona_screen::encode::mf::MfEncoder::new();
        if let (Ok(capture), Ok(encoder)) = (capture, encoder) {
            return Box::new(LiveSource::new(capture, encoder, emitter));
        }
        Box::new(UnavailableSource::new(
            persona_screen::plan::PERMISSION,
            emitter,
        ))
    }
    #[cfg(not(windows))]
    {
        let _ = window;
        Box::new(UnavailableSource::new(
            persona_screen::plan::PERMISSION,
            emitter,
        ))
    }
}

type StreamPair = Result<(Box<dyn Read + Send>, Box<dyn Write + Send>), String>;

fn connect(endpoint: Endpoint) -> StreamPair {
    match endpoint {
        Endpoint::Tcp(addr) => {
            let stream =
                std::net::TcpStream::connect(&addr).map_err(|e| format!("connect {addr}: {e}"))?;
            let _ = stream.set_nodelay(true);
            let read = stream.try_clone().map_err(|e| format!("clone: {e}"))?;
            Ok((Box::new(read), Box::new(stream)))
        }
        #[cfg(unix)]
        Endpoint::Unix(path) => {
            let stream = std::os::unix::net::UnixStream::connect(&path)
                .map_err(|e| format!("connect {path}: {e}"))?;
            let read = stream.try_clone().map_err(|e| format!("clone: {e}"))?;
            Ok((Box::new(read), Box::new(stream)))
        }
        #[cfg(not(unix))]
        Endpoint::Unix(path) => Err(format!(
            "unix sockets are unavailable on this system: {path}"
        )),
    }
}

fn run_stream(endpoint: Endpoint, token: &str, fake: bool) -> Result<(), String> {
    let (mut reader, mut writer) = connect(endpoint)?;
    writer
        .write_all(format!("{token}\n").as_bytes())
        .map_err(|e| format!("token: {e}"))?;
    writer.flush().map_err(|e| format!("token: {e}"))?;

    let emitter = Emitter::new(writer);
    let source: Arc<Mutex<Box<dyn ScreenSource + Send>>> =
        Arc::new(Mutex::new(make_source(fake, None, emitter)));
    let clock = Instant::now();
    let stopped = Arc::new(AtomicBool::new(false));

    // The capture and timer thread: pump() takes any picture the backend has ready and runs the source's ticks.
    let pump_source = source.clone();
    let pump_stop = stopped.clone();
    std::thread::spawn(move || {
        while !pump_stop.load(Ordering::Relaxed) {
            if let Ok(mut guard) = pump_source.lock() {
                guard.pump(clock.elapsed().as_micros() as u64);
            }
            std::thread::sleep(Duration::from_millis(5));
        }
    });

    let mut parser = Parser::new();
    let mut buffer = vec![0u8; 64 * 1024];
    let result = 'stream: loop {
        let read = match reader.read(&mut buffer) {
            Ok(0) => break Ok(()),
            Ok(n) => n,
            Err(e) => break Err(format!("read: {e}")),
        };
        let raws = match parser.push(&buffer[..read]) {
            Ok(raws) => raws,
            Err(e) => break Err(format!("wire: {e:?}")),
        };
        for raw in raws {
            let message = match Message::decode(raw.kind, &raw.body) {
                Ok(message) => message,
                Err(e) => break 'stream Err(format!("wire: {e:?}")),
            };
            if let Ok(mut guard) = source.lock() {
                dispatch(guard.as_mut(), &message, clock.elapsed().as_micros() as u64);
            }
        }
    };

    stopped.store(true, Ordering::Relaxed);
    if let Ok(mut guard) = source.lock() {
        guard.stop();
    }
    result
}

fn warn(text: &str) {
    eprintln!("persona-screen: {text}");
}
