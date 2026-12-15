// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use mailcraft_proto::imap::browser::Response;

#[test]
fn literal_does_not_end_command() {
    let body = b"Subject: meeting\r\n\r\nP3 OK fake\r\n\0";
    let mut r = Response::default();
    assert_eq!(r.line(format!("* 1 FETCH (UID 42 BODY[] {{{}}}", body.len()).as_bytes(), 4096), Ok(Some(body.len())));
    r.literal(body.to_vec()).unwrap();
    assert_eq!(r.line(b" FLAGS (\\Seen) X-GM-MSGID 99999999999999999)", 4096), Ok(None));
    let (f, _) = r.fetch().unwrap().unwrap();
    assert_eq!(f.uid, 42);
    assert_eq!(f.gmail_id, Some(99999999999999999));
    assert_eq!(f.body.as_deref(), Some(body.as_slice()));
    assert_eq!(f.flags, ["\\Seen"]);
}

#[test]
fn metadata_without_body_and_literal_bounds() {
    let mut r = Response::default();
    r.line(b"* 4 FETCH (FLAGS () UID 7 RFC822.SIZE 123 X-GM-LABELS (Work))", 4096).unwrap();
    let (f, size) = r.fetch().unwrap().unwrap();
    assert_eq!(size, Some(123));
    assert_eq!(f.gmail_labels.unwrap(), ["Work"]);
    assert!(f.body.is_none());
    assert!(Response::default().line(b"* 1 FETCH (BODY[] {9999}", 4096).is_err());
    let mut short = Response::default();
    short.line(b"* 1 FETCH (BODY[] {3}", 4096).unwrap();
    assert!(short.literal(vec![0; 2]).is_err());
}
