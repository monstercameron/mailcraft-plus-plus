// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use super::*;

#[test]
fn suggestion_opens_an_appointment_without_creating_an_event_or_inviting_anyone() {
    let now = mailcraft_time::iso_to_timestamp("2026-10-14T16:00", 0).unwrap();
    let mut mailbox = mailcraft_engine::sample::mailbox(now, 0);
    let id = mailbox.messages.values().find(|m| !m.draft).unwrap().id;
    let m = mailbox.message_mut(id).unwrap();
    m.subject = "Re: Tuesday planning".into();
    m.date = now;
    m.body.html = None;
    m.body.text = "Meet on October 20, 2026 at 11:30 AM.".into();
    let message = Arc::new(m.clone());
    let session = mailcraft_engine::Session::at(mailbox, now, 0);
    let count = session.mailbox.events.len();
    let mut app = MailApp::new(session, Default::default());
    let items = candidates(&mut app, &egui::Context::default(), &message);
    assert_eq!(items.len(), 1);
    let reminders = &app.session.mailbox.mail_date_reminders;
    assert_eq!(reminders.len(), 1);
    assert_eq!(reminders[0].message, id);
    assert_eq!(reminders[0].day, "2026-10-20");
    assert!(!reminders[0].dismissed);
    assert_eq!(app.session.mailbox.events.len(), count);
    open(&mut app, &message, &items[0]);
    let opened = crate::windows::inspect(&app);
    assert_eq!(opened[0]["kind"], "newEvent");
    assert_eq!(opened[0]["meeting"], false);
    assert_eq!(app.session.mailbox.events.len(), count);
}
