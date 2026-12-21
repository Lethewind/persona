//! Persona Screen: the capture-and-encode helper for persona's live-screen video channel
//! (docs/extensions/computer-use.md "Live screen video (#3954)").
//!
//! The helper speaks the video wire (spec/fixtures/screen-video) to the node, which joins it to the live screen's
//! session and relays it to the phone or the browser. This crate is the Windows counterpart of the Mac's
//! ScreenCaptureKit + VideoToolbox helper:
//!
//! - wire: the framed messages, a streaming parser, and the message bodies both sides agree on;
//! - plan, rate, refinement, timing: the decisions the source makes from the client's start, update and report
//!   messages, ported from apple/Packages/PersonaScreenCore so both helpers behave alike;
//! - session: the frame loop that ties a capture backend and an encoder backend to those decisions;
//! - capture::dxgi and encode::mf: the Windows backends (DXGI desktop duplication, Media Foundation hardware encode).
//!
//! Everything but the two backends is portable and has no clock or I/O of its own, so the tests drive it on any host.

pub mod annexb;
pub mod args;
pub mod bench;
pub mod capture;
pub mod encode;
pub mod plan;
pub mod rate;
pub mod refinement;
pub mod session;
pub mod source;
pub mod timing;
pub mod wire;
