//! How the helper was launched (src/args.rs).

use persona_screen::args::{parse, Endpoint, Mode, ParseError};

fn argv(list: &[&str]) -> Vec<String> {
    list.iter().map(|s| s.to_string()).collect()
}

#[test]
fn stream_mode() {
    let parsed = parse(&argv(&[
        "--connect",
        "127.0.0.1:51234",
        "--token",
        "abc123",
    ]))
    .unwrap();
    assert_eq!(
        parsed.mode,
        Mode::Stream {
            endpoint: Endpoint::Tcp("127.0.0.1:51234".into()),
            token: "abc123".into()
        }
    );
    assert!(parsed.display.is_none());
    assert!(!parsed.fake);
}

#[test]
fn a_socket_is_accepted_the_way_the_mac_node_starts_its_helper() {
    let parsed = parse(&argv(&["--socket", "/tmp/s.sock", "--token", "t"])).unwrap();
    assert_eq!(
        parsed.mode,
        Mode::Stream {
            endpoint: Endpoint::Unix("/tmp/s.sock".into()),
            token: "t".into()
        }
    );
}

#[test]
fn preflight_wins_over_a_stream_and_asking_wins_over_nothing() {
    assert_eq!(
        parse(&argv(&["--preflight"])).unwrap().mode,
        Mode::Preflight
    );
    assert_eq!(
        parse(&argv(&["--connect", "a:1", "--token", "t", "--preflight"]))
            .unwrap()
            .mode,
        Mode::Preflight
    );
}

#[test]
fn diagnose_is_a_mode_of_its_own() {
    assert_eq!(parse(&argv(&["--diagnose"])).unwrap().mode, Mode::Diagnose);
    assert_eq!(
        parse(&argv(&["--preflight", "--diagnose"])).unwrap().mode,
        Mode::Preflight,
        "preflight wins"
    );
}

#[test]
fn bench_takes_a_number_of_seconds() {
    assert_eq!(
        parse(&argv(&["--bench", "10"])).unwrap().mode,
        Mode::Bench { seconds: 10 }
    );
    assert_eq!(
        parse(&argv(&["--bench", "x"])),
        Err(ParseError::BadValue("--bench".into()))
    );
}

#[test]
fn display_fake_and_unknown_flags() {
    let parsed = parse(&argv(&[
        "--connect",
        "a:1",
        "--token",
        "t",
        "--display",
        "3",
        "--fake",
        "--future",
        "x",
    ]))
    .unwrap();
    assert_eq!(parsed.display, Some(3));
    assert!(parsed.fake);
}

#[test]
fn window_is_off_unless_asked_for() {
    assert!(!parse(&argv(&["--bench", "5"])).unwrap().window);
    assert!(parse(&argv(&["--bench", "5", "--window"])).unwrap().window);
}

#[test]
fn errors() {
    assert_eq!(
        parse(&argv(&["--connect"])),
        Err(ParseError::MissingValue("--connect".into()))
    );
    assert_eq!(
        parse(&argv(&["--preflight", "--display", "x"])),
        Err(ParseError::BadValue("--display".into()))
    );
    assert_eq!(parse(&argv(&["--token", "t"])), Err(ParseError::NoMode));
    assert_eq!(parse(&argv(&["--connect", "a:1"])), Err(ParseError::NoMode));
}

#[test]
fn version_is_a_mode_of_its_own() {
    assert_eq!(parse(&argv(&["version"])).unwrap().mode, Mode::Version);
}
