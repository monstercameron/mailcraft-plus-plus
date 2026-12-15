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

#[test]
fn conflicts_use_half_open_local_time_and_visible_busy_occurrences() {
    use mailcraft_model::{Event, Freq, Recurrence, ShowAs};
    let now = mailcraft_time::iso_to_timestamp("2026-10-14T16:00", 0).unwrap();
    let mut mailbox = mailcraft_engine::sample::mailbox(now, 0);
    mailbox.events.clear();
    let start = mailcraft_time::parse_iso("2026-10-20T11:30").unwrap().0;
    let id = mailbox
        .add_event(Event { start, end: start.add_minutes(30), recurrence: Some(Recurrence::every(Freq::Daily)), ..Default::default() })
        .unwrap();
    let mut s = mailcraft_engine::Session::at(mailbox, now, 0);
    let proposed = |minutes| detect::Found { start: start.add_minutes(minutes), all_day: false, source: String::new() };
    assert!(!conflicts(&s, &proposed(-30)));
    assert!(!conflicts(&s, &proposed(30)));
    assert!(conflicts(&s, &proposed(-29)));
    assert!(conflicts(&s, &proposed(1440)));
    assert!(conflicts(&s, &detect::Found { start: mailcraft_time::DateTime::at_midnight(start.date), all_day: true, source: String::new() }));
    let ctx = egui::Context::default();
    let items = Arc::new(vec![proposed(0)]);
    let first = busy_items(&ctx, &s, &items);
    assert_eq!(*first, [true]);
    assert!(Arc::ptr_eq(&first, &busy_items(&ctx, &s, &items)));
    s.mailbox.event_mut(id).unwrap().show_as = ShowAs::Free;
    s.mailbox_changed();
    assert_eq!(*busy_items(&ctx, &s, &items), [false]);
    let event = s.mailbox.event_mut(id).unwrap();
    event.show_as = ShowAs::Busy;
    event.cancelled = true;
    assert!(!conflicts(&s, &proposed(0)));
    let event = s.mailbox.event_mut(id).unwrap();
    event.cancelled = false;
    event.end = event.start;
    assert!(!conflicts(&s, &proposed(-5)));
}
