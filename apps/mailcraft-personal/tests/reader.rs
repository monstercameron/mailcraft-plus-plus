// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use base64::{Engine, engine::general_purpose::STANDARD};
use personal_reader::decode;
use serde_json::{Value, json};

fn example() -> Value {
    json!({"snapshot":"a".repeat(64),"next":0,"folders":["Inbox"],"rows":[
    {"id":"b".repeat(64),"sender":"Sample","email":"sample@example.org","subject":"Verification code",
    "preview":"A preview","summary":"Private note","folder":"Inbox","date":100,"important":true,"read":false,
    "due":"2026-12-16","excluded":false,"categories":["Work"],
    "raw":STANDARD.encode("Content-Type: text/plain; charset=utf-8\r\n\r\nYour verification code is 003 971.")}
    ]})
}

#[test]
fn code_is_extracted_from_mime_and_exclusions_win() {
    let mut data = example();
    let fields = decode(data.to_string().as_bytes()).unwrap();
    assert!(fields.iter().any(|s| s == "003971"));
    data["rows"][0]["excluded"] = json!(true);
    let safe = decode(data.to_string().as_bytes()).unwrap();
    assert!(!safe.iter().any(|s| s == "003971" || s == "Private note" || s == "2026-12-16"));
}

#[test]
fn rejects_unbounded_and_incomplete_responses() {
    let mut data = example();
    data["rows"] = json!(vec![data["rows"][0].clone(); 31]);
    assert!(decode(data.to_string().as_bytes()).is_none());
    assert!(decode(b"{}").is_none());
    assert!(decode(&vec![0; 13 * 1024 * 1024 + 1]).is_none());
    let mut data = example();
    data["rows"][0]["raw"] = json!("invalid data");
    assert!(decode(data.to_string().as_bytes()).is_none());
}

#[test]
fn code_matches_the_visible_part_only() {
    let mut data = example();
    data["rows"][0]["raw"] = json!(STANDARD.encode(
        "MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=part\r\n\r\n--part\r\nContent-Type: text/plain\r\n\r\nYour verification code is 991122.\r\n--part\r\nContent-Type: text/html\r\n\r\n<p>Your verification code is 443322.</p>\r\n--part--\r\n"
    ));
    let fields = decode(data.to_string().as_bytes()).unwrap();
    assert!(fields.iter().any(|s| s == "443322"));
    assert!(fields.iter().all(|s| !s.contains("991122")));
}
