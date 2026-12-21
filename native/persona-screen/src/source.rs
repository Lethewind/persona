//! The capture-and-encode side of the helper, behind one trait: the frame loop (session::LiveSource) and the stub that
//! answers start with paused implement it, and dispatch() routes the client's messages to it.

use std::io::{self, Write};
use std::sync::{Arc, Mutex};

use crate::wire::{Message, Paused, Report, Start, Update};

/// Where a source writes the messages it produces. Cloneable and safe to call from any thread: the helper frames each
/// message and writes it to the stream socket.
#[derive(Clone)]
pub struct Emitter {
    sink: Arc<Mutex<Box<dyn Write + Send>>>,
}

impl Emitter {
    pub fn new(sink: Box<dyn Write + Send>) -> Self {
        Self {
            sink: Arc::new(Mutex::new(sink)),
        }
    }

    /// An emitter that drops everything, for a source built before its stream exists.
    pub fn discard() -> Self {
        Self::new(Box::new(io::sink()))
    }

    /// Frames and writes one message. A write error ends the stream at the reader; the helper never retries.
    pub fn emit(&self, message: &Message) {
        if let Ok(mut sink) = self.sink.lock() {
            let _ = sink.write_all(&message.framed());
            let _ = sink.flush();
        }
    }
}

/// A source of encoded video for one stream. Every call carries "now" (microseconds on the helper's monotonic clock),
/// so the source keeps no clock of its own and a test drives it with any timeline.
pub trait ScreenSource {
    /// Begin (or re-begin) capture for these parameters. The source answers with hello, then format and a keyframe, or
    /// with paused when it cannot capture (no permission, locked, no such display).
    fn start(&mut self, start: &Start, now: u64);

    /// Apply new parameters (bitrate, fps, size, display, or paused) without tearing the stream down.
    fn update(&mut self, update: &Update, now: u64);

    /// Encode the next frame as a keyframe (after a decoding error, or a layer that missed the last one).
    fn request_keyframe(&mut self);

    /// A receiver report, driving bandwidth adaptation.
    fn receive(&mut self, report: &Report, now: u64);

    /// Stop capture and release the encoder. The helper calls this when the stream closes.
    fn stop(&mut self);

    /// Called often by the runtime (every few milliseconds): take any picture the capture backend has ready and run
    /// the source's timers. A source with no capture of its own does nothing.
    fn pump(&mut self, _now: u64) {}
}

struct BufferSink(Arc<Mutex<Vec<u8>>>);

impl Write for BufferSink {
    fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
        if let Ok(mut buffer) = self.0.lock() {
            buffer.extend_from_slice(bytes);
        }
        Ok(bytes.len())
    }

    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}

/// An emitter and the buffer it writes to: for tests and for --fake.
pub fn channel() -> (Emitter, Arc<Mutex<Vec<u8>>>) {
    let buffer = Arc::new(Mutex::new(Vec::new()));
    let emitter = Emitter::new(Box::new(BufferSink(buffer.clone())));
    (emitter, buffer)
}

/// A source that cannot capture: it answers start with paused, so the client stays on RFB.
pub struct UnavailableSource {
    reason: String,
    emitter: Emitter,
}

impl UnavailableSource {
    pub fn new(reason: impl Into<String>, emitter: Emitter) -> Self {
        Self {
            reason: reason.into(),
            emitter,
        }
    }
}

impl ScreenSource for UnavailableSource {
    fn start(&mut self, _start: &Start, _now: u64) {
        self.emitter.emit(&Message::Paused(Paused {
            reason: self.reason.clone(),
        }));
    }

    fn update(&mut self, _update: &Update, _now: u64) {}
    fn request_keyframe(&mut self) {}
    fn receive(&mut self, _report: &Report, _now: u64) {}

    fn stop(&mut self) {}
}

/// Routes a client -> helper message to the source. Helper -> client types are ignored: the helper never receives them.
pub fn dispatch(source: &mut dyn ScreenSource, message: &Message, now: u64) {
    match message {
        Message::Start(start) => source.start(start, now),
        Message::Update(update) => source.update(update, now),
        Message::Keyframe => source.request_keyframe(),
        Message::Report(report) => source.receive(report, now),
        _ => {}
    }
}
