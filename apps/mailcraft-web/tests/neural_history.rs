// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
#[path = "../src/history_plan.rs"]
mod history_plan;

use history_plan::{
    MAX_COMBINED_JOBS, NavigationBlocker, NavigationState, active_draft_blocker, credit_warning, filed_message_count, is_reconnect_error,
    navigation_blocker, page_search, plan_dispatch, resync_all_warning,
};
use mailcraft_model::neural_history::{
    HistoryCursor, HistoryRange, HistoryRetry, HistoryRun, HistoryState, MAX_HISTORY_PENDING, MAX_PAGE, MAX_WAIT, PAUSE_DELAY,
};
use mailcraft_model::{FolderKind, Mailbox, Message};
use std::collections::HashSet;

#[test]
fn mailbox_snapshot_compatibility_and_round_trip() {
    // Old snapshot without neuralHistory deserializes cleanly to None.
    let old_mb = Mailbox::with_local_account("Test", "test@example.org");
    let old_json = serde_json::to_string(&old_mb).unwrap();
    assert!(!old_json.contains("neuralHistory"));
    let restored_old: Mailbox = serde_json::from_str(&old_json).unwrap();
    assert_eq!(restored_old.neural_history, None);

    // Malformed or unknown neuralHistory in a newer/corrupt file degrades leniently to None.
    let mut raw: serde_json::Value = serde_json::from_str(&old_json).unwrap();
    raw["neuralHistory"] = serde_json::json!({"state": "unknownFutureMode", "pending": "invalid"});
    let lenient: Mailbox = serde_json::from_value(raw).unwrap();
    assert_eq!(lenient.neural_history, None);

    // Active progress round-trips intact through encrypted mailbox JSON (including frozen until upper bound).
    let mut mb = Mailbox::with_local_account("Test", "test@example.org");
    let account = mb.accounts[0].id;
    let mut run = HistoryRun::start(account, 42, HistoryRange::Days90, 1_700_000_000, 1_707_776_000, 350);
    run.page = 2;
    run.enqueue_batch(&[101, 102, 103], Some(HistoryCursor { date: 1_700_050_000, uid: 103 }));
    assert!(run.record_outcome(101, true, false));
    assert!(run.record_skip(102));
    run.pause("Paused by user.");
    mb.neural_history = Some(run.clone());

    let encoded = serde_json::to_vec(&mb).unwrap();
    let mut decoded: Mailbox = serde_json::from_slice(&encoded).unwrap();
    assert_eq!(decoded.neural_history, Some(run));
    decoded.repair();
    let saved = decoded.neural_history.unwrap();
    assert_eq!(saved.page, 2);
    assert_eq!(saved.until, 1_707_776_000);
    assert_eq!(saved.checked, 1);
    assert_eq!(saved.filed, 1);
    assert_eq!(saved.skipped, 1);
    assert!(saved.is_paused());
    assert!(saved.pending.contains_key(&103));

    // Legacy HistoryRun JSON without `until` still deserializes cleanly with until == 0.
    let mut legacy_val: serde_json::Value = serde_json::from_slice(&encoded).unwrap();
    legacy_val["neuralHistory"].as_object_mut().unwrap().remove("until");
    let legacy: Mailbox = serde_json::from_value(legacy_val).unwrap();
    assert_eq!(legacy.neural_history.unwrap().until, 0);
}

#[test]
fn history_run_pause_resume_backoff_and_cursor_monotonicity() {
    let mut run = HistoryRun::start(1, 7, HistoryRange::Days30, 1_700_000_000, 1_702_592_000, 10);
    assert!(run.matches(1, 7));
    assert!(!run.matches(1, 8));
    assert!(!run.matches(1, 0));

    let added = run.enqueue_batch(&[50, 49, 48], Some(HistoryCursor { date: 1_700_100_000, uid: 48 }));
    assert_eq!(added, 3);
    // Out-of-order cursor must never regress.
    run.enqueue_batch(&[], Some(HistoryCursor { date: 1_700_200_000, uid: 60 }));
    assert_eq!(run.cursor, Some(HistoryCursor { date: 1_700_100_000, uid: 48 }));

    // Retry triples 3s -> 9s -> 27s (PAUSE_DELAY) and never overflows.
    assert_eq!(run.retry(49, 1000), Some(3_000));
    assert_eq!(run.retry(49, 4000), Some(9_000));
    assert_eq!(run.retry(49, 13_000), Some(PAUSE_DELAY));
    assert_eq!(run.due(20_000, &HashSet::new(), 10), vec![48, 50]);

    // Pause stops dispatching; Resume clears pause reason and resets retry timers for immediate retry.
    run.pause("Paused after repeated errors.");
    assert_eq!(run.state, HistoryState::Paused);
    assert!(run.due(100_000, &HashSet::new(), 10).is_empty());
    run.resume();
    assert!(run.is_running());
    assert!(run.pause_reason.is_empty());
    assert_eq!(run.due(0, &HashSet::new(), 10), vec![48, 49, 50]);

    // Completing clears pending and reports 100%.
    run.complete();
    assert!(run.is_completed());
    assert!(run.pending.is_empty());
    assert_eq!(run.fraction(), 1.0);

    // Retry saturation at MAX_WAIT and u64::MAX safety.
    let mut r = HistoryRetry::default();
    for _ in 0..30 {
        r.fail(50);
    }
    assert_eq!(r.delay, MAX_WAIT);
    r.fail(u64::MAX);
    assert_eq!(r.due, u64::MAX);
}

#[test]
fn history_run_bounds_pending_and_clamps_untrusted_data() {
    let mut run = HistoryRun::start(1, 5, HistoryRange::All, 0, 0, 100);
    let uids: Vec<u32> = (1..=60).collect();
    let added = run.enqueue_batch(&uids, Some(HistoryCursor { date: 100, uid: 60 }));
    assert_eq!(added, MAX_HISTORY_PENDING);
    assert_eq!(run.pending.len(), MAX_HISTORY_PENDING);
    // Cursor does not advance when the batch was truncated.
    assert_eq!(run.cursor, None);

    run.page = 9999;
    run.since = 500;
    run.until = 100;
    run.pause_reason = "x".repeat(400);
    run.pending.insert(0, HistoryRetry::default());
    run.clamp();
    assert_eq!(run.page, MAX_PAGE);
    assert_eq!(run.since, 500);
    assert_eq!(run.until, 500);
    assert_eq!(run.pause_reason.chars().count(), 240);
    assert!(!run.pending.contains_key(&0));
}

#[test]
fn range_cutoffs_and_credit_warnings() {
    assert_eq!(HistoryRange::default(), HistoryRange::Days7);
    assert_eq!(HistoryRange::ALL, [HistoryRange::Days7, HistoryRange::Days30, HistoryRange::Days90, HistoryRange::Days365, HistoryRange::All]);
    let now = 1_765_000_000i64;
    assert_eq!(HistoryRange::All.cutoff(now), 0);
    assert_eq!(HistoryRange::All.window(now), (0, 0));
    assert_eq!(HistoryRange::Days7.window(now), (now - 7 * 86_400, now));
    assert_eq!(HistoryRange::Days30.window(now), (now - 30 * 86_400, now));
    assert_eq!(HistoryRange::Days90.window(now), (now - 90 * 86_400, now));
    assert_eq!(HistoryRange::Days365.window(now), (now - 365 * 86_400, now));

    let warn_connected = credit_warning(42, HistoryRange::Days30, false, true, 10);
    assert!(warn_connected.contains("42"));
    assert!(warn_connected.contains("API credits"));
    assert!(!warn_connected.contains("paused"));

    let warn_disconnected = credit_warning(42, HistoryRange::All, true, false, 5);
    assert!(warn_disconnected.contains("Luna"));
    assert!(warn_disconnected.contains("5 messages without cached bodies"));
    assert!(is_reconnect_error("Use Sync Inbox to reconnect Gmail and download this message."));
}

#[test]
fn combined_ten_slot_priority_incoming_over_manual_and_history() {
    let active = HashSet::from([1, 2, 3, 4]); // 4 active, 6 slots left
    let incoming_due = [10, 11, 12, 13];
    let manual_due = [13, 20, 21]; // 13 duplicates incoming
    let history_due = [11, 20, 30, 31, 32]; // 11 duplicates incoming, 20 duplicates manual
    let incoming_pending = HashSet::from([10, 11, 12, 13, 30]); // 30 owned by incoming

    let plan = plan_dispatch(&active, &incoming_due, &manual_due, &history_due, &incoming_pending);
    assert_eq!(plan.incoming, vec![10, 11, 12, 13]);
    assert_eq!(plan.manual, vec![20, 21]);
    assert!(plan.history.is_empty());
    assert_eq!(active.len() + plan.incoming.len() + plan.manual.len() + plan.history.len(), MAX_COMBINED_JOBS);

    // When incoming has fewer items than free slots, history takes only remaining slots and skips incoming_pending UIDs.
    let active2 = HashSet::from([1, 2, 3, 4, 5, 6, 7]); // 3 slots free
    let plan2 = plan_dispatch(&active2, &[10], &[], &[30, 31, 32, 33], &incoming_pending);
    assert_eq!(plan2.incoming, vec![10]);
    assert_eq!(plan2.history, vec![31, 32]);
    assert_eq!(active2.len() + plan2.incoming.len() + plan2.history.len(), MAX_COMBINED_JOBS);
}

#[test]
fn page_search_and_navigation_guards_prevent_unsaved_or_draft_navigation() {
    assert_eq!(page_search("", 2), "?inbox=2");
    assert_eq!(page_search("?inbox=0", 1), "?inbox=1");
    assert_eq!(page_search("?webgl&inbox=0&foo=1", 3), "?webgl&foo=1&inbox=3");
    assert_eq!(page_search("?inbox=1", 999), format!("?inbox={MAX_PAGE}"));

    let clean = NavigationState {
        writer: true,
        clean: true,
        settled: true,
        syncing: false,
        offline: false,
        active_jobs: false,
        composing_drafts: 0,
        editing_signature: false,
        dialog_open: false,
        filter_subview_open: false,
        target_page: 1,
    };
    assert_eq!(navigation_blocker(clean), None);

    let draft_open = NavigationState { composing_drafts: 1, ..clean };
    let blocker = navigation_blocker(draft_open).unwrap();
    assert_eq!(blocker, NavigationBlocker::DraftOpen);
    assert!(blocker.should_auto_pause());

    let unsaved = NavigationState { clean: false, ..clean };
    assert_eq!(navigation_blocker(unsaved), Some(NavigationBlocker::UnsavedChanges));
    assert!(!NavigationBlocker::UnsavedChanges.should_auto_pause());

    let unsettled = NavigationState { settled: false, ..clean };
    assert_eq!(navigation_blocker(unsettled), Some(NavigationBlocker::UnsavedChanges));

    let active = NavigationState { active_jobs: true, ..clean };
    assert_eq!(navigation_blocker(active), Some(NavigationBlocker::ActiveJobs));

    let dialog = NavigationState { dialog_open: true, ..clean };
    assert_eq!(navigation_blocker(dialog), Some(NavigationBlocker::DialogOpen));

    let sig = NavigationState { editing_signature: true, ..clean };
    assert_eq!(navigation_blocker(sig), Some(NavigationBlocker::EditingSignature));
    assert!(NavigationBlocker::EditingSignature.should_auto_pause());

    assert_eq!(active_draft_blocker(0, false), None);
    assert_eq!(active_draft_blocker(1, false), Some(NavigationBlocker::DraftOpen));
    assert_eq!(active_draft_blocker(0, true), Some(NavigationBlocker::EditingSignature));
}

#[test]
fn resync_all_counts_filed_mail_and_warns_even_with_zero_inbox_candidates() {
    let mut mb = Mailbox::with_local_account("Test", "test@example.org");
    let account = mb.accounts[0].id;
    let inbox = mb.folder_of_kind(account, FolderKind::Inbox).unwrap();
    let archive = mb.folder_of_kind(account, FolderKind::Archive).unwrap();
    let drafts = mb.folder_of_kind(account, FolderKind::Drafts).unwrap();
    let junk = mb.folder_of_kind(account, FolderKind::Junk).unwrap();
    let travel = mb.add_folder(account, None, "Travel").unwrap();

    // Negative cases: Inbox, Drafts, and Junk are excluded from filed rescan count.
    mb.add_message(Message { account, folder: inbox, uid: 1, ..Default::default() }).unwrap();
    mb.add_message(Message { account, folder: drafts, draft: true, ..Default::default() }).unwrap();
    mb.add_message(Message { account, folder: junk, ..Default::default() }).unwrap();
    assert_eq!(filed_message_count(&mb, account), 0);

    // Positive cases: Custom and Archive folders are counted.
    mb.add_message(Message { account, folder: travel, ..Default::default() }).unwrap();
    mb.add_message(Message { account, folder: archive, ..Default::default() }).unwrap();
    assert_eq!(filed_message_count(&mb, account), 2);

    let zero_inbox_warn = resync_all_warning(0, 2, false, true, 0);
    assert!(zero_inbox_warn.contains("API credits"));
    assert!(zero_inbox_warn.contains("0 eligible messages"));
    assert!(zero_inbox_warn.contains("up to 2 previously filed messages in custom folders and Archive"));

    let full_warn = resync_all_warning(120, 15, true, false, 7);
    assert!(full_warn.contains("Luna"));
    assert!(full_warn.contains("120 eligible messages"));
    assert!(full_warn.contains("up to 15 previously filed messages in custom folders and Archive"));
    assert!(full_warn.contains("7 Inbox messages without cached bodies"));
}
