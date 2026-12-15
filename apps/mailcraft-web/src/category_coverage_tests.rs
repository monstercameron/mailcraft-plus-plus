// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

use super::*;
use mailcraft_model::{Address, FolderKind, Message};

fn build_session(entries: &[(&str, &str)]) -> (Session, Id) {
    let mut mb = Mailbox::with_local_account("Test", "test@example.org");
    let account = mb.accounts[0].id;
    let inbox = mb.folder_of_kind(account, FolderKind::Inbox).unwrap();
    for &(from, subject) in entries {
        mb.add_message(Message {
            account,
            folder: inbox,
            from: Address::new("", from),
            subject: subject.into(),
            unfetched: true,
            ..Default::default()
        })
        .unwrap();
    }
    (Session::new(mb), account)
}

fn index_of(wizard: &Wizard, name: &str) -> usize {
    wizard.suggestions.iter().position(|item| item.name == name).unwrap()
}

#[test]
fn no_selection_reports_zero_coverage_and_all_matches_as_additional_unique() {
    let (session, account) = build_session(&[
        ("sender@example.org", "Password reset"),
        ("sender@example.org", "Password reset invoice"),
        ("sender@example.org", "Invoice"),
        ("sender@example.org", "Invoice"),
        ("sender@example.org", "Hello there"),
    ]);

    let wizard = Wizard::scan(&session, account, &Default::default());
    assert_eq!(wizard.scanned, 5);
    assert_eq!(wizard.suggestions.len(), 2);
    assert_eq!(wizard.suggestions[0].name, "Receipts");
    assert_eq!(wizard.suggestions[1].name, "Account Security");

    let cov = wizard.coverage();
    assert_eq!(cov.selected, 0);
    assert_eq!(cov.unique, 0);
    assert_eq!(cov.overlap, 0);
    assert_eq!(wizard.topic_coverage(0), Some(TopicCoverage { unique: 3, shared: 0 }));
    assert_eq!(wizard.topic_coverage(1), Some(TopicCoverage { unique: 2, shared: 0 }));
    assert_eq!(coverage_summary(wizard.scanned, &cov), "0 of 5 messages covered (0%) · 0 in multiple categories");
    assert_eq!(coverage_summary(0, &Coverage::EMPTY), "No eligible messages loaded.");
    assert_eq!(topic_coverage_label(3, TopicCoverage { unique: 3, shared: 0 }, false), "3 matches · +3 unique · 0 shared");
}

#[test]
fn overlap_and_toggles_keep_unique_and_shared_totals_fresh() {
    let (session, account) = build_session(&[
        ("sender@example.org", "Password reset"),
        ("sender@example.org", "Password reset"),
        ("sender@example.org", "Password reset invoice"),
        ("sender@example.org", "Password reset invoice"),
        ("sender@example.org", "Invoice"),
        ("sender@example.org", "Hello there"),
    ]);

    let mut wizard = Wizard::scan(&session, account, &Default::default());
    assert_eq!(wizard.scanned, 6);
    assert_eq!(wizard.suggestions.len(), 2);
    assert_eq!(wizard.suggestions[0].name, "Account Security");
    assert_eq!(wizard.suggestions[0].matches, 4);
    assert_eq!(wizard.suggestions[0].examples.len(), 3);
    assert_eq!(wizard.suggestions[1].name, "Receipts");
    assert_eq!(wizard.suggestions[1].matches, 3);
    assert_eq!(wizard.suggestions[1].examples.len(), 3);

    wizard.suggestions[0].selected = true;
    let first = wizard.coverage();
    assert_eq!(first.selected, 1);
    assert_eq!(first.unique, 4);
    assert_eq!(first.overlap, 0);
    assert_eq!(wizard.sync_coverage(), first);
    assert_eq!(wizard.topic_coverage(0), Some(TopicCoverage { unique: 4, shared: 0 }));
    assert_eq!(wizard.topic_coverage(1), Some(TopicCoverage { unique: 1, shared: 2 }));
    assert_eq!(topic_coverage_label(4, TopicCoverage { unique: 4, shared: 0 }, true), "4 matches · 4 unique · 0 shared");
    assert_eq!(topic_coverage_label(3, TopicCoverage { unique: 1, shared: 2 }, false), "3 matches · +1 unique · 2 shared");

    wizard.suggestions[1].selected = true;
    let both = wizard.coverage();
    assert_eq!(both.selected, 2);
    assert_eq!(both.unique, 5);
    assert_eq!(both.overlap, 2);
    assert_eq!(wizard.sync_coverage(), both);
    assert_eq!(wizard.topic_coverage(0), Some(TopicCoverage { unique: 2, shared: 2 }));
    assert_eq!(wizard.topic_coverage(1), Some(TopicCoverage { unique: 1, shared: 2 }));
    assert_eq!(coverage_summary(wizard.scanned, &both), "5 of 6 messages covered (83%) · 2 in multiple categories");

    wizard.suggestions[0].selected = false;
    let only_receipts = wizard.sync_coverage();
    assert_eq!(only_receipts.selected, 1);
    assert_eq!(only_receipts.unique, 3);
    assert_eq!(only_receipts.overlap, 0);
    assert_eq!(wizard.topic_coverage(0), Some(TopicCoverage { unique: 2, shared: 2 }));
    assert_eq!(wizard.topic_coverage(1), Some(TopicCoverage { unique: 3, shared: 0 }));

    wizard.suggestions[1].selected = false;
    let none = wizard.sync_coverage();
    assert_eq!(none.selected, 0);
    assert_eq!(none.unique, 0);
    assert_eq!(none.overlap, 0);
    assert_eq!(wizard.topic_coverage(0), Some(TopicCoverage { unique: 4, shared: 0 }));
    assert_eq!(wizard.topic_coverage(1), Some(TopicCoverage { unique: 3, shared: 0 }));
}

#[test]
fn triple_overlap_never_double_or_triple_counts_messages() {
    let (session, account) = build_session(&[
        ("sender@example.org", "Password reset invoice flight"),
        ("sender@example.org", "Password reset invoice flight"),
        ("sender@example.org", "Password reset invoice"),
        ("sender@example.org", "Password reset"),
        ("sender@example.org", "Invoice"),
        ("sender@example.org", "Flight"),
        ("sender@example.org", "Job alert"),
    ]);

    let mut wizard = Wizard::scan(&session, account, &Default::default());
    assert_eq!(wizard.scanned, 7);
    assert_eq!(wizard.suggestions.len(), 3);

    let sec = index_of(&wizard, "Account Security");
    let rec = index_of(&wizard, "Receipts");
    let trv = index_of(&wizard, "Travel");
    assert_eq!((sec, rec, trv), (0, 1, 2));

    wizard.suggestions[sec].selected = true;
    wizard.suggestions[rec].selected = true;
    wizard.suggestions[trv].selected = true;
    let all_three = wizard.sync_coverage();
    assert_eq!(all_three.selected, 3);
    assert_eq!(all_three.unique, 6);
    assert_eq!(all_three.overlap, 3);
    assert_eq!(wizard.topic_coverage(sec), Some(TopicCoverage { unique: 1, shared: 3 }));
    assert_eq!(wizard.topic_coverage(rec), Some(TopicCoverage { unique: 1, shared: 3 }));
    assert_eq!(wizard.topic_coverage(trv), Some(TopicCoverage { unique: 1, shared: 2 }));

    wizard.suggestions[trv].selected = false;
    let two = wizard.sync_coverage();
    assert_eq!(two.selected, 2);
    assert_eq!(two.unique, 5);
    assert_eq!(two.overlap, 3);
    assert_eq!(wizard.topic_coverage(trv), Some(TopicCoverage { unique: 1, shared: 2 }));
}

#[test]
fn excluded_sender_is_omitted_from_scan_and_coverage() {
    let (session, account) = build_session(&[
        ("blocked@example.org", "Password reset invoice"),
        ("blocked@example.org", "Password reset invoice"),
        ("blocked@example.org", "Flight"),
        ("blocked@example.org", "Flight"),
        ("allowed@example.org", "Password reset"),
        ("allowed@example.org", "Password reset invoice"),
        ("allowed@example.org", "Invoice"),
    ]);

    let mut excluded = mailcraft_ui_egui::ScanExclusions::default();
    excluded.add("blocked@example.org").unwrap();
    let mut wizard = Wizard::scan(&session, account, &excluded);
    assert_eq!(wizard.scanned, 3);
    assert_eq!(wizard.suggestions.len(), 2);

    let sec = index_of(&wizard, "Account Security");
    let rec = index_of(&wizard, "Receipts");
    wizard.suggestions[sec].selected = true;
    wizard.suggestions[rec].selected = true;

    let cov = wizard.sync_coverage();
    assert_eq!(cov.selected, 2);
    assert_eq!(cov.unique, 3);
    assert_eq!(cov.overlap, 1);
    assert_eq!(wizard.topic_coverage(sec), Some(TopicCoverage { unique: 1, shared: 1 }));
    assert_eq!(wizard.topic_coverage(rec), Some(TopicCoverage { unique: 1, shared: 1 }));
    for item in &wizard.suggestions {
        for id in &item.examples {
            let msg = session.mailbox.message(*id).unwrap();
            assert_eq!(msg.from.email, "allowed@example.org");
        }
    }
}
