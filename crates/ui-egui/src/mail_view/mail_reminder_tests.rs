// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! A reminder's hit target is independent of the message beneath it.
use crate::people_view::testing;
use mailcraft_model::Id;
use serde_json::json;

fn due() -> (testing::Window, Id, Vec<Id>) {
    let mut w = testing::window("view.mail");
    w.state_mut().execute("ui.dismissReminder", json!({"all":true})).unwrap();
    w.state_mut().execute("folder.select", json!({"kind":"inbox"})).unwrap();
    w.state_mut().execute("view.conversations", json!({"value":false})).unwrap();
    w.run_steps(3);
    let s = &mut w.state_mut().session;
    let before: Vec<_> = s.rows().iter().map(|r| r.id).collect();
    let id = *before.last().unwrap();
    let today = s.today();
    s.mailbox.remember_mail_days(id, today, [today.add_days(1)]);
    s.mailbox_changed();
    w.run_steps(3);
    assert_eq!(w.state_mut().session.rows().first().unwrap().id, id);
    (w, id, before)
}

#[test]
fn dismissing_restores_the_order_and_leaves_the_message_untouched() {
    let (mut w, id, before) = due();
    let original = w.state().session.mailbox.message(id).unwrap().clone();
    let rect = w.state().hit.rect("dismissReminder", id).unwrap();
    assert!(rect.bottom() <= w.state().hit.rect("message", id).unwrap().top());
    testing::click(&mut w, rect.center(), egui::PointerButton::Primary, 1);
    w.run_steps(3);
    assert_eq!(w.state_mut().session.rows().iter().map(|r| r.id).collect::<Vec<_>>(), before);
    assert!(w.state().hit.rect("dismissReminder", id).is_none());
    assert_eq!(w.state().session.mailbox.message(id), Some(&original));
}

#[test]
fn excluding_the_sender_removes_an_existing_reminder() {
    let (mut w, id, _) = due();
    let sender = w.state().session.mailbox.message(id).unwrap().from.email.clone();
    w.state_mut().ui.never_scan.add(&sender).unwrap();
    w.run_steps(3);
    assert!(!w.state().session.mailbox.mail_date_reminders.iter().any(|r| r.message == id));
    assert!(w.state().hit.rect("dismissReminder", id).is_none());
}
