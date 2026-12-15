// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use base64::{Engine, engine::general_purpose::STANDARD};
use personal_reader::decode_page;
use serde_json::{Value, json};

fn runs(raw: &str, detail: bool) -> String {
    let page = json!({"snapshot":"a".repeat(64),"next":0,"folders":[],"rows":[{
        "id":"b".repeat(64),"sender":"Sample","email":"sample@example.org","subject":"Newsletter",
        "preview":"","summary":"","folder":"Inbox","date":100,"important":false,"read":false,
        "due":"","excluded":false,"categories":[],"raw":STANDARD.encode(raw)
    }]});
    decode_page(page.to_string().as_bytes(), detail).unwrap().pop().unwrap()
}

#[test]
fn native_runs_only_in_open_message() {
    let mime = "Content-Type: text/html; charset=utf-8\r\n\r\n<h1>Travel &amp; plans</h1><table><tr><td><b>How</b> <i>soon</i>?</td></tr></table><img src='https://example.org/banner.png' alt='Banner'><script>badcode</script><style>p{background:url(https://example.org/track)}</style><p style='display:none'>concealed</p><img src='https://example.org/pixel' height='1'><img src='http://example.org/insecure'><a href='javascript:evil()'>words</a><iframe src='https://example.org/frame'></iframe>";
    assert!(runs(mime, false).is_empty());
    let rich = runs(mime, true);
    for bad in ["badcode", "concealed", "javascript", "insecure", "/pixel", "/track", "/frame", "<img", "<h1>"] {
        assert!(!rich.contains(bad), "{bad}");
    }
    let list: Vec<Value> = serde_json::from_str(&rich).unwrap();
    assert!(list.iter().any(|r| r["text"] == "Travel & plans" && r["style"] == 33));
    assert!(list.iter().any(|r| r["text"] == "How" && r["style"] == 1));
    assert!(list.iter().any(|r| r["text"] == "soon" && r["style"] == 2));
    assert!(list.iter().any(|r| r["picture"] == "https://example.org/banner.png"));
}

#[test]
fn inline_parts_are_raster_only_and_plain_text_stays_plain() {
    assert!(runs("Content-Type: text/plain\r\n\r\n<b>literal</b>", true).is_empty());
    let mime = "MIME-Version: 1.0\r\nContent-Type: multipart/related; boundary=a\r\n\r\n--a\r\nContent-Type: text/html\r\n\r\n<p>Inline</p><img src='cid:logo'><img src='data:image/svg+xml;base64,PHN2Zy8+'><img src='file:///bad'>\r\n--a\r\nContent-Type: image/png\r\nContent-ID: <logo>\r\nContent-Transfer-Encoding: base64\r\n\r\niVBORw0KGgoAAAANSUhEUg==\r\n--a--\r\n";
    let rich = runs(mime, true);
    assert!(rich.contains("inline:iVBOR"));
    assert!(!rich.contains("PHN2") && !rich.contains("file:"));
}

#[test]
fn image_budget_and_oversized_html() {
    let mut html = String::from("Content-Type: text/html\r\n\r\n");
    for n in 0..40 {
        html.push_str(&format!("<img src='https://example.org/p{n}'>"));
    }
    assert_eq!(runs(&html, true).matches("\"picture\"").count(), 10);
    assert!(runs(&format!("{html}{}", "x".repeat(3 * 1024 * 1024)), true).is_empty());
}
