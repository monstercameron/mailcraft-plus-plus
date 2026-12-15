// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use super::*;
#[test]
fn grounded_results() {
    assert!(valid_answer("One update [M1]. Next date [M2].", 2));
    for text in ["No references", "Bad [M3]", "[M1] [M0]", "[M1] [M01]", "Open https://example.org [M1]"] {
        assert!(!valid_answer(text, 2));
    }
}
fn sample() -> MailApp {
    let now = mailcraft_time::iso_to_timestamp("2026-10-14T16:00", 0).unwrap();
    let mut mb = mailcraft_engine::sample::mailbox(now, 0);
    let id = mb.messages.values().find(|m| !m.draft).unwrap().id;
    let m = mb.message_mut(id).unwrap();
    m.subject = "Project meeting".into();
    m.body.html = None;
    m.body.text = "Can you review the proposal from private@example.org?".into();
    let mut s = mailcraft_engine::Session::at(mb, now, 0);
    s.sel.messages = vec![id];
    MailApp::new(s, Default::default())
}
#[test]
fn protections() {
    let mut app = sample();
    let id = app.session.sel.messages[0];
    let m = app.session.mailbox.message(id).unwrap();
    let mail = m.from.email.clone();
    assert!(!source(&app, m, 4000).unwrap().contains("private@example.org"));
    app.ui.never_scan.add(&mail).unwrap();
    assert!(source(&app, app.session.mailbox.message(id).unwrap(), 4000).is_none());
}
#[test]
fn no_implicit_drafts_or_questions() {
    let mut app = sample();
    assert!(collect(&mut app, 15, None, "").is_err());
    assert!(collect(&mut app, 4, None, "  ").is_err());
    assert!(clean("Verification code 482910", 200).is_none());
}
#[test]
fn weekday_slots_and_bounds() {
    let app = sample();
    let slots = windows(&app);
    assert!(!slots.is_empty() && slots.len() <= 3);
    assert!(slots.iter().all(|t| !t.contains("2026-10-17") && !t.contains("2026-10-18")));
    assert_eq!(clean(&"a ".repeat(9000), 600).unwrap().chars().count(), 599);
}
