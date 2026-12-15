// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Inbox reminders are a view over mail, never a change to the mail.
use super::*;
use mailcraft_model::Mailbox;

const NOW: i64 = 1_791_993_600;

fn inbox(mb: Mailbox, now: i64) -> Session {
    let mut s = Session::at(mb, now, -5 * 60);
    s.view.folder = s.mailbox.inbox().unwrap();
    s.view.conversations = false;
    s
}

#[test]
fn local_day_dismissal_survives_reopen_and_later_days_are_independent() {
    let mut s = inbox(crate::sample::mailbox(NOW, 0), NOW);
    let normal = rows(&s);
    let id = normal.last().unwrap().id;
    let today = s.today();
    let first = today.add_days(2);
    let second = today.add_days(5);
    assert!(s.mailbox.remember_mail_days(id, today, [today, first, first, second]));
    assert_eq!(s.mailbox.mail_date_reminders.len(), 2);
    assert_eq!(rows(&s), normal);
    let saved = serde_json::to_value(&s.mailbox).unwrap();
    assert_eq!(saved["mailDateReminders"][0]["day"], first.iso());
    let mut s = inbox(serde_json::from_value(saved).unwrap(), NOW + 86400);
    assert_eq!(rows(&s).first().unwrap().mail_reminder, Some((id, first)));
    let original = s.mailbox.message(id).unwrap().clone();
    assert!(s.mailbox.dismiss_mail_day(id, first));
    assert!(!s.mailbox.remember_mail_days(id, s.today(), [first]));
    assert_eq!(s.mailbox.message(id), Some(&original));
    assert_eq!(rows(&s).last().unwrap().id, id);
    let mb = s.mailbox;
    for (n, expected) in [(2, None), (4, Some((id, second))), (5, Some((id, second))), (6, None)] {
        let s = inbox(mb.clone(), NOW + n * 86400);
        assert_eq!(rows(&s).first().unwrap().mail_reminder, expected);
    }
}

#[test]
fn promotion_precedes_groups_and_is_reversible_in_each_sort() {
    let mut s = inbox(crate::sample::mailbox(NOW, 0), NOW);
    for sort in [SortBy::Categories, SortBy::Date, SortBy::Subject] {
        s.view.sort = sort;
        s.view.conversations = true;
        let normal = rows(&s);
        let id = *normal.last().unwrap().members.last().unwrap();
        let tomorrow = s.today().add_days(1);
        s.mailbox.remember_mail_days(id, s.today(), [tomorrow]);
        let promoted = rows(&s);
        assert_eq!(promoted.first().unwrap().mail_reminder, Some((id, tomorrow)));
        assert_eq!(promoted.iter().filter(|r| r.members.contains(&id)).count(), 1);
        s.mailbox.dismiss_mail_day(id, tomorrow);
        assert_eq!(rows(&s), normal);
        s.mailbox.mail_date_reminders.clear();
    }
}
