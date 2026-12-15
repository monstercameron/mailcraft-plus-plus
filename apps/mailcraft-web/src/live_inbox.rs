// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Time limits in browser wall-clock milliseconds. Neither missed timers
//! nor a clock change should mean waiting indefinitely for another event.

pub fn renewal_due(now: f64, deadline: f64, absolute: f64, idle_seconds: u32) -> bool {
    now < deadline && deadline < absolute && deadline - now <= f64::from(idle_seconds) * 500.
}

// The server sends a status at least once a minute even if mail is quiet.
pub fn stale(now: f64, last: f64, ready: bool) -> bool {
    now < last || now - last >= if ready { 90_000. } else { 10_000. }
}
