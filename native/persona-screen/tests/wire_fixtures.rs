//! The video wire's shared cases (spec/fixtures/screen-video): every message the Swift helper and the browser's client
//! frame is decoded, checked against what the case says it is, and re-encoded. The binary cases must come back byte
//! for byte; the JSON ones must carry exactly the fields the case names (a field a side doesn't know is skipped).

use std::fs;
use std::path::PathBuf;

use persona_screen::wire::*;
use serde_json::Value;

fn fixture() -> Value {
    let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../spec/fixtures/screen-video/messages.json");
    let text = fs::read_to_string(&path).unwrap_or_else(|e| panic!("{}: {e}", path.display()));
    serde_json::from_str(&text).expect("the fixture is JSON")
}

fn from_hex(text: &str) -> Vec<u8> {
    assert_eq!(text.len() % 2, 0, "hex");
    (0..text.len() / 2)
        .map(|i| u8::from_str_radix(&text[i * 2..i * 2 + 2], 16).expect("hex"))
        .collect()
}

fn json_without_type(expected: &Value) -> Value {
    let mut object = expected.as_object().expect("an object").clone();
    object.remove("type");
    Value::Object(object)
}

/// What a case says the message is.
fn expected_message(expected: &Value) -> Message {
    let kind = expected["type"].as_str().expect("type");
    let number = |key: &str| expected[key].as_u64().unwrap() as i64;
    match kind {
        "hello" => {
            Message::Hello(serde_json::from_value(json_without_type(expected)).expect("hello"))
        }
        "format" => Message::Format(Format {
            parameter_sets: expected["parameter_sets_hex"]
                .as_array()
                .expect("parameter_sets_hex")
                .iter()
                .map(|v| from_hex(v.as_str().expect("hex")))
                .collect(),
        }),
        "frame" => Message::Frame(Frame {
            number: number("number") as u32,
            capture_micros: number("capture_micros") as u64,
            flags: number("flags") as u8,
            sample: from_hex(expected["sample_hex"].as_str().expect("sample_hex")),
        }),
        "heartbeat" => Message::Heartbeat(
            serde_json::from_value(json_without_type(expected)).expect("heartbeat"),
        ),
        "paused" => {
            Message::Paused(serde_json::from_value(json_without_type(expected)).expect("paused"))
        }
        "resumed" => Message::Resumed,
        "timing" => {
            Message::Timing(serde_json::from_value(json_without_type(expected)).expect("timing"))
        }
        "encoding" => Message::Encoding(
            serde_json::from_value(json_without_type(expected)).expect("encoding"),
        ),
        "start" => {
            Message::Start(serde_json::from_value(json_without_type(expected)).expect("start"))
        }
        "report" => Message::Report(Report {
            last_frame: number("last_frame") as u32,
            capture_micros: number("capture_micros") as u64,
            arrival_micros: number("arrival_micros") as u64,
            bytes_since_last: number("bytes_since_last") as u32,
            flags: number("flags") as u8,
        }),
        "keyframe" => Message::Keyframe,
        "update" => {
            Message::Update(serde_json::from_value(json_without_type(expected)).expect("update"))
        }
        "unknown" => Message::Unknown {
            kind: number("code") as u8,
            body: from_hex(expected["body_hex"].as_str().expect("body_hex")),
        },
        other => panic!("a case type this test doesn't know: {other}"),
    }
}

/// JSON equality that treats 1 and 1.0 as the same number (the Swift side writes a whole double without a point).
fn same_json(a: &Value, b: &Value) -> bool {
    match (a, b) {
        (Value::Number(x), Value::Number(y)) => x.as_f64() == y.as_f64(),
        (Value::Array(x), Value::Array(y)) => {
            x.len() == y.len() && x.iter().zip(y).all(|(i, j)| same_json(i, j))
        }
        (Value::Object(x), Value::Object(y)) => {
            x.len() == y.len()
                && x.iter()
                    .all(|(k, v)| y.get(k).map(|w| same_json(v, w)).unwrap_or(false))
        }
        _ => a == b,
    }
}

#[test]
fn every_shared_case_decodes_to_what_it_says_and_reencodes() {
    let document = fixture();
    let cases = document["cases"].as_array().expect("cases");
    assert!(
        cases.len() >= 19,
        "the fixture has the whole message set: {}",
        cases.len()
    );
    for case in cases {
        let name = case["name"].as_str().expect("name");
        let bytes = from_hex(case["input"]["frame_hex"].as_str().expect("frame_hex"));
        let exact = case["exact"].as_bool().expect("exact");
        let expected = expected_message(&case["expected"]);

        let mut parser = Parser::new();
        let raws = parser
            .push(&bytes)
            .unwrap_or_else(|e| panic!("{name}: {e:?}"));
        assert_eq!(raws.len(), 1, "{name}: one whole message");
        let decoded = Message::decode(raws[0].kind, &raws[0].body)
            .unwrap_or_else(|e| panic!("{name}: {e:?}"));
        assert_eq!(decoded, expected, "{name}");

        let reframed = decoded.framed();
        if exact {
            assert_eq!(reframed, bytes, "{name}: byte for byte");
        } else {
            let body = &reframed[5..];
            let mine: Value =
                serde_json::from_slice(body).unwrap_or_else(|e| panic!("{name}: {e}"));
            assert!(
                same_json(&mine, &json_without_type(&case["expected"])),
                "{name}: {mine} vs {}",
                case["expected"]
            );
        }

        let mut again = Parser::new();
        let raws = again.push(&reframed).expect("re-parse");
        assert_eq!(raws.len(), 1, "{name}");
        assert_eq!(
            Message::decode(raws[0].kind, &raws[0].body).unwrap(),
            expected,
            "{name}: round trip"
        );
    }
}

#[test]
fn a_stream_cut_anywhere_still_decodes_every_message() {
    let document = fixture();
    let mut all = Vec::new();
    let mut messages = Vec::new();
    for case in document["cases"].as_array().unwrap() {
        let bytes = from_hex(case["input"]["frame_hex"].as_str().unwrap());
        let expected = expected_message(&case["expected"]);
        all.extend_from_slice(&bytes);
        messages.push(expected);
    }
    let mut parser = Parser::new();
    let mut decoded = Vec::new();
    for byte in &all {
        for raw in parser.push(&[*byte]).unwrap() {
            decoded.push(Message::decode(raw.kind, &raw.body).unwrap());
        }
    }
    assert_eq!(decoded, messages);
}

#[test]
fn framing_and_errors() {
    // A keyframe is just its type byte: length 1, big-endian.
    assert_eq!(Message::Keyframe.framed(), vec![0, 0, 0, 1, 18]);

    // format: u8 count, then (u16 length + bytes) each.
    let format = Message::Format(Format {
        parameter_sets: vec![vec![0xAA], vec![0xBB, 0xCC]],
    })
    .framed();
    assert_eq!(&format[..5], &[0, 0, 0, 9, 2]);
    assert_eq!(&format[5..], &[2, 0, 1, 0xAA, 0, 2, 0xBB, 0xCC]);

    // A length over the cap closes the stream rather than allocating.
    let mut parser = Parser::new();
    assert_eq!(
        parser.push(&[0x7F, 0xFF, 0xFF, 0xFF, 1]),
        Err(WireError::MessageTooLong(0x7FFF_FFFF))
    );

    // A frame body too short for its fixed fields.
    assert_eq!(
        Message::decode(KIND_FRAME, &[0, 0, 0, 1, 0, 0]),
        Err(WireError::Truncated)
    );
    // A control body that is not JSON.
    assert_eq!(
        Message::decode(KIND_HELLO, b"not json"),
        Err(WireError::BadJson)
    );
    // A type this side doesn't know is kept as it came, so it is skipped by its length.
    assert_eq!(
        Message::decode(200, &[7, 7, 7]),
        Ok(Message::Unknown {
            kind: 200,
            body: vec![7, 7, 7]
        })
    );
}

#[test]
fn tier_fields_are_optional_both_ways_and_snake_case() {
    let old = br#"{"display":null,"max_size":1920,"fps":60,"max_kbps":12000,"codecs":["hevc"]}"#;
    let Message::Start(start) = Message::decode(KIND_START, old).unwrap() else {
        panic!("start")
    };
    assert!(start.scale.is_none());
    assert!(!start.tiered());

    let body = Message::Start(Start {
        display: Some(1),
        max_size: 1920,
        fps: 60,
        max_kbps: 12_000,
        codecs: vec!["hevc".into()],
        scale: None,
        min_kbps: None,
        target_kbps: None,
        path: None,
    })
    .framed();
    let object: Value = serde_json::from_slice(&body[5..]).unwrap();
    let keys: Vec<&String> = object.as_object().unwrap().keys().collect();
    assert_eq!(
        keys,
        ["codecs", "display", "fps", "max_kbps", "max_size"],
        "nothing new for an old helper"
    );

    let update = Message::Update(Update {
        min_kbps: Some(2_000),
        target_kbps: Some(3_000),
        ..Update::default()
    });
    let body = update.framed();
    let object: Value = serde_json::from_slice(&body[5..]).unwrap();
    assert_eq!(object["min_kbps"], 2_000);
    assert_eq!(object["target_kbps"], 3_000);

    let hello = br#"{"version":1,"codec":"hevc","display":1,"width":1920,"height":1080}"#;
    let Message::Hello(hello) = Message::decode(KIND_HELLO, hello).unwrap() else {
        panic!("hello")
    };
    assert!(hello.points.is_none() && hello.pixels.is_none() && hello.features.is_none());
    let body = Message::Hello(hello).framed();
    let object: Value = serde_json::from_slice(&body[5..]).unwrap();
    assert!(
        object.get("features").is_none(),
        "an unset optional stays off the wire"
    );
}
