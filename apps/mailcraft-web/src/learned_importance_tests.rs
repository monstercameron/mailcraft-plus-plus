// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use crate::learned_importance::{Lesson, arrival};
use mailcraft_model::Id;
use mailcraft_ui_egui::MailApp;
fn sample() -> (MailApp, Vec<Id>) {
    let now = 1791993600;
    let mut mb = mailcraft_engine::sample::mailbox(now, 0);
    let inbox = mb.inbox().unwrap();
    mb.folder_mut(inbox).unwrap().uid_validity = 17;
    mb.folder_mut(inbox).unwrap().uid_seen = 41;
    let ids: Vec<_> = mb.messages_in(inbox).take(4).map(|m| m.id).collect();
    for (i, id) in ids.iter().enumerate() {
        let m = mb.message_mut(*id).unwrap();
        m.from.email = "audit@example.test".into();
        m.subject = "Quarterly audit deadline".into();
        m.body.html = None;
        m.body.text = "Review the budget with secret@example.test.".into();
        m.uid = 41 + i as u32;
    }
    mb.learned_importance.manual(ids[0], true);
    (MailApp::new(mailcraft_engine::Session::at(mb, now, 0), Default::default()), ids)
}

#[test]
fn owner_correction_overrides_a_previous_rule_and_new_arrivals() {
    let (mut app, ids) = sample();
    let lesson = Lesson::capture(&app, ids[0], true).unwrap();
    let prompt = lesson.prompt("Deadlines need action").unwrap().to_string();
    assert!(prompt.contains("Deadlines need action") && !prompt.contains("example.test"));
    let rule = lesson.compile(Some(r#"{"reason":"Financial deadlines","terms":["quarterly","audit","malicious"]}"#), "", false);
    assert_eq!(rule.terms, ["audit", "quarterly"]);
    assert!(app.session.mailbox.learned_importance.teach(rule));
    assert!(!arrival(&mut app, ids[1], 17, 40));
    assert!(!arrival(&mut app, ids[1], 18, 42));
    assert!(arrival(&mut app, ids[1], 17, 42));
    assert!(app.session.mailbox.learned_importance.important(ids[1]));
    assert!(!arrival(&mut app, ids[1], 17, 42));
    app.session.mailbox.learned_importance.manual(ids[1], false);
    let negative = Lesson::capture(&app, ids[1], false).unwrap().compile(None, "Routine reports", false);
    assert!(app.session.mailbox.learned_importance.teach(negative));
    assert!(arrival(&mut app, ids[2], 17, 43));
    assert!(!app.session.mailbox.learned_importance.important(ids[2]));
    assert!(app.session.mailbox.learned_importance.important(ids[0]));
    assert!(!arrival(&mut app, ids[1], 17, 45));
    app.session.mailbox.learned_importance.manual(ids[0], false);
    assert!(!lesson.current(&app));
    assert_eq!(app.session.mailbox.learned_importance.rules.len(), 1);
}

#[test]
fn owner_only_can_broaden_and_privacy_blocks_learning() {
    let (mut app, ids) = sample();
    let lesson = Lesson::capture(&app, ids[0], true).unwrap();
    let rule = lesson.compile(Some(r#"{"sender_only":true,"terms":[]}"#), "", false);
    assert!(!rule.sender_only);
    assert!(app.session.mailbox.learned_importance.teach(rule));
    app.session.mailbox.message_mut(ids[1]).unwrap().subject = "Company picnic".into();
    assert!(!arrival(&mut app, ids[1], 17, 42));
    assert!(app.session.mailbox.learned_importance.teach(lesson.compile(None, "", true)));
    assert!(arrival(&mut app, ids[1], 17, 42));
    app.session.mailbox.message_mut(ids[2]).unwrap().from.email = "elsewhere@example.test".into();
    assert!(!arrival(&mut app, ids[2], 17, 43));
    assert!(lesson.prompt("Verification code: 123456").is_none());
    app.session.mailbox.message_mut(ids[0]).unwrap().body.text = "Verification code: 123456".into();
    assert!(Lesson::capture(&app, ids[0], true).is_none());
    app.ui.never_scan.add("audit@example.test").unwrap();
    assert!(!lesson.current(&app));
    assert!(!arrival(&mut app, ids[3], 17, 44));
}

#[test]
fn brief_subject_learns_from_matching_local_excerpt_without_sender_wide_promotion() {
    let (mut app, ids) = sample();
    for id in &ids {
        let m = app.session.mailbox.message_mut(*id).unwrap();
        m.subject = "Re: Update".to_owned();
        m.body.text = "Quarterly audit deadline".to_owned();
    }
    let lesson = Lesson::capture(&app, ids[0], true).unwrap();
    let rule = lesson.compile(None, "", false);
    assert!(rule.terms.len() >= 2);
    assert!(app.session.mailbox.learned_importance.teach(rule));
    assert!(arrival(&mut app, ids[1], 17, 42));
    app.session.mailbox.message_mut(ids[2]).unwrap().body.text = "Celebration dinner menu".into();
    assert!(!arrival(&mut app, ids[2], 17, 43));
}
