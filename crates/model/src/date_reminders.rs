// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! A reminder stores no message content and never changes a server flag.
use crate::{Id, Mailbox};
use mailcraft_time::Date;
use serde::{Deserialize, Serialize};

pub const MAX_REMINDERS: usize = 4096;

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct MailDateReminder {
    pub message: Id,
    /// The event's local calendar day, independent of daylight saving transitions.
    pub day: String,
    #[serde(default)]
    pub dismissed: bool,
}

impl Mailbox {
    /// Multiple matches on one day share one reminder. Keep dismissals so opening
    /// the same message again, even on another device, cannot re-arm the day.
    pub fn remember_mail_days(&mut self, message: Id, today: Date, days: impl IntoIterator<Item = Date>) -> bool {
        let mut changed = false;
        for date in days {
            if date <= today {
                continue;
            }
            let day = date.iso();
            if self.mail_date_reminders.iter().any(|r| r.message == message && r.day == day) {
                continue;
            }
            if self.mail_date_reminders.len() >= MAX_REMINDERS {
                let today = today.iso();
                self.mail_date_reminders.retain(|r| r.day >= today);
                if self.mail_date_reminders.len() >= MAX_REMINDERS {
                    break;
                }
            }
            self.mail_date_reminders.push(MailDateReminder { message, day, dismissed: false });
            changed = true;
        }
        changed
    }

    pub fn dismiss_mail_day(&mut self, message: Id, day: Date) -> bool {
        let day = day.iso();
        let mut changed = false;
        for r in &mut self.mail_date_reminders {
            if r.message == message && r.day == day && !r.dismissed {
                r.dismissed = true;
                changed = true;
            }
        }
        changed
    }
}
