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
    assert_eq!(rule.terms, ["audit", "deadline", "quarterly"]);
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

#[test]
fn held_out_subjects_separate_outcomes_and_repeated_sender_templates() {
    // Run through the actual feedback and marking path, including a model
    // response that incorrectly drops the distinguishing outcome word.
    let pairs = [
        ("Mortgage payment failed", "Your mortgage payment was declined", "Mortgage payment receipt"),
        ("Mortgage payment failed", "Payment failure on mortgage", "Mortgage payment received"),
        ("Insurance claim denied", "Insurance claim rejected", "Insurance claim approved"),
        ("Quarterly audit deadline", "Audit deadline approaching", "Quarterly audit newsletter"),
        ("Dental appointment cancelled", "Dentist appointment cancellation", "Dental appointment confirmed"),
        ("Interview rescheduled", "Interview postponed", "Interview preparation workshop"),
        ("Invoice overdue", "Overdue invoices", "Invoice receipt"),
        ("Payroll deposit failed", "Payroll deposit rejected", "Payroll deposit successful"),
        ("Tax filing deadline", "Tax filing due", "Tax filing completed"),
        ("Grant application approved", "Grant application accepted", "Grant application denied"),
        ("Subscription payment overdue", "Unpaid subscription payment", "Subscription payment successful"),
        ("Budget audit", "Re: budget audits", "Budget workshop"),
    ];
    let mut failures = Vec::new();
    for (source, positive, negative) in pairs {
        let (mut app, ids) = sample();
        app.session.mailbox.message_mut(ids[0]).unwrap().subject = source.into();
        let lesson = Lesson::capture(&app, ids[0], true).unwrap();
        let rule = lesson.compile(Some(r#"{"terms":["payment","mortgage"]}"#), "", false);
        assert!(app.session.mailbox.learned_importance.teach(rule.clone()));
        for (i, subject, want) in [(1, positive, true), (2, negative, false)] {
            app.session.mailbox.message_mut(ids[i]).unwrap().subject = subject.into();
            arrival(&mut app, ids[i], 17, 41 + i as u32);
            if app.session.mailbox.learned_importance.important(ids[i]) != want {
                failures.push((source, subject, rule.terms.clone()));
            }
        }
    }
    assert!(failures.is_empty(), "{failures:?}");
}

#[test]
fn explicit_sender_default_respects_topic_exceptions_and_owner_marks() {
    let (mut app, ids) = sample();
    app.session.mailbox.learned_importance.manual(ids[0], false);
    let exception = Lesson::capture(&app, ids[0], false).unwrap().compile(None, "Routine", false);
    assert!(app.session.mailbox.learned_importance.teach(exception));
    app.session.mailbox.learned_importance.manual(ids[1], true);
    let broad = Lesson::capture(&app, ids[1], true).unwrap().compile(None, "", true);
    assert!(app.session.mailbox.learned_importance.teach(broad.clone()));
    assert!(arrival(&mut app, ids[2], 17, 43));
    assert!(!app.session.mailbox.learned_importance.important(ids[2]));
    app.session.mailbox.message_mut(ids[3]).unwrap().subject = "Budget negotiations".into();
    assert!(arrival(&mut app, ids[3], 17, 44));
    assert!(app.session.mailbox.learned_importance.important(ids[3]));
    let before = app.session.mailbox.learned_importance.clone();
    assert_eq!(crate::learned_importance::sample(&app, &broad), (3, 3, 1));
    assert_eq!(app.session.mailbox.learned_importance, before);
    app.ui.never_scan.add("audit@example.test").unwrap();
    assert_eq!(crate::learned_importance::sample(&app, &broad), (0, 0, 0));
}

#[test]
fn already_fetched_evidence_for_unloaded_body_and_code_guard() {
    use crate::learned_importance::{apply_arrival, incoming_terms};
    let (mut app, ids) = sample();
    let rule = Lesson::capture(&app, ids[0], true).unwrap().compile(None, "", false);
    assert!(app.session.mailbox.learned_importance.teach(rule));
    let m = app.session.mailbox.message_mut(ids[1]).unwrap();
    m.unfetched = true;
    m.subject = "Re: Update".into();
    m.list_excerpt = None;
    m.list_summary = None;
    let terms = incoming_terms(&m.subject, "Quarterly audit deadline tomorrow").unwrap();
    assert!(!arrival(&mut app, ids[1], 17, 42));
    assert!(apply_arrival(&mut app, ids[1], 17, 42, Some(&terms)));
    assert!(incoming_terms("Budget approval", "Verification code: 123456").is_none());
    let quoted = incoming_terms("Update", "Thanks!\nOn Monday, someone wrote:\nQuarterly audit deadline").unwrap();
    assert!(!quoted.iter().any(|s| s == "audit"));
    let m = app.session.mailbox.message_mut(ids[2]).unwrap();
    m.body.text = "Verification code: 123456".into();
    assert!(!arrival(&mut app, ids[2], 17, 43));
}
