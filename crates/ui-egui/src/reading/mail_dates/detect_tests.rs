// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

use super::*;

fn when(s: &str) -> i64 {
    mailcraft_time::iso_to_timestamp(s, 0).unwrap()
}

#[test]
fn upcoming_mail_dates_are_relative_to_the_message_not_the_reader() {
    let sent = when("2026-12-14T19:10");
    let now = when("2026-12-15T14:00");
    let found = scan("Your trip on January 12", "Tomorrow at 10 am. Please reply by Friday at 3:45 PM.\n12 Jan 2027 at noon", sent, now, Zone::UTC);
    assert_eq!(found.len(), 2);
    assert_eq!(found[0].start.iso(), "2026-12-18T15:45:00");
    assert_eq!(found[1].start.iso(), "2027-01-12T12:00:00");
    assert!(found[0].source.contains("Friday"));
    assert!(scan("Tomorrow", "Friday at 10 AM", sent, when("2027-02-01"), Zone::UTC).is_empty());
}

#[test]
fn converts_explicit_zones_and_filters_expired_times() {
    let now = when("2026-12-15T12:15");
    let found = scan("", "2026-12-15 11:00\nDec 15th 2026 at 9 am ET\n2026-12-16T07:10:00+02:00\nDec 17 at 9:30 CST", now, now, Zone::UTC);
    assert_eq!(found.len(), 3);
    assert_eq!(found[0].start.iso(), "2026-12-15T14:00:00");
    assert_eq!(found[1].start.iso(), "2026-12-16T05:10:00");
    assert!(found[2].all_day);
}

#[test]
fn rejects_identifiers_ambiguous_dates_and_quoted_replies() {
    let now = when("2026-12-15T12:15");
    let text = "Order #20261229 | 12/01/2027 https://example.org/2027-01-04 Feb 29, 2027\n> January 30, 2027\nDue 12/24/2026\nOn Wed, Dec 23, 2026 sender wrote:\nDec 28, 2026";
    let found = scan("Due 2026-12-24", text, now, now, Zone::UTC);
    assert_eq!(found.len(), 1);
    assert_eq!(found[0].start.date.iso(), "2026-12-24");
    assert!(found[0].all_day);
    assert!(scan("", "Tomorrow", 0, now, Zone::UTC).is_empty());
}

#[test]
fn bounded_hostile_content() {
    let now = when("2026-12-15");
    assert!(scan("", &format!("{} 2027-01-02", "\u{1f305}".repeat(5000)), now, now, Zone::UTC).is_empty());
    let found = scan("", "2027-01-01 2027-01-02 2027-01-03 2027-01-04 2027-01-05 2027-01-06", now, now, Zone::UTC);
    assert_eq!(found.len(), 5);
}

#[test]
fn handles_summer_offsets_and_clock_punctuation() {
    let now = when("2026-12-15");
    let hits = scan("", "Monday, June 21, 2027 at 3p.m. PT\n2027-06-22 08:30 - arrival", now, now, Zone::UTC);
    assert_eq!(hits.len(), 2);
    assert_eq!(hits[0].start.iso(), "2027-06-21T22:00:00");
    assert_eq!(hits[1].start.iso(), "2027-06-22T08:30:00");
}
