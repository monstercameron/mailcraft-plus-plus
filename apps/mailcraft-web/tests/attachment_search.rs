// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

#[path = "../src/attachment_search.rs"]
mod attachment_search;

use attachment_search::{AttachmentView, MAX_QUERY_CHARS, MatchSummary, SortOrder};
use std::collections::HashSet;

#[test]
fn unicode_case_insensitive_substring_and_whitespace_handling() {
    let items = [
        ("2026-invoice.pdf", 1_200),
        ("menu-café.png", 3_400),
        ("CAFÉ_SUMMARY.TXT", 600),
        ("übung-notes.md", 800),
        ("STRAẞE-map.jpg", 2_500),
        ("ωμεγα-data.csv", 900),
        ("отчёт-Q1.xlsx", 4_100),
    ];
    let mut view = AttachmentView::default();
    view.load(items);

    assert_eq!(view.summary(), MatchSummary { matched_count: 7, total_count: 7, matched_bytes: 13_500, total_bytes: 13_500 });

    // Accented Latin case-insensitive search with leading/trailing whitespace.
    *view.query_mut() = "  CAFÉ  ".into();
    assert!(view.has_query());
    assert!(view.sync());
    assert_eq!(view.visible_indices(), &[2, 1]);
    assert_eq!(view.summary(), MatchSummary { matched_count: 2, total_count: 7, matched_bytes: 4_000, total_bytes: 13_500 });

    // Umlaut uppercase query matches lowercase filename.
    *view.query_mut() = "ÜBUNG".into();
    assert!(view.sync());
    assert_eq!(view.visible_indices(), &[3]);

    // Capital sharp S (ẞ) lowercases to ß and matches lowercase query.
    *view.query_mut() = "straße".into();
    assert!(view.sync());
    assert_eq!(view.visible_indices(), &[4]);

    // Greek and Cyrillic case folding.
    *view.query_mut() = "ΩΜΕΓΑ".into();
    assert!(view.sync());
    assert_eq!(view.visible_indices(), &[5]);

    *view.query_mut() = "ОТЧЁТ".into();
    assert!(view.sync());
    assert_eq!(view.visible_indices(), &[6]);

    // Whitespace-only query matches all files.
    *view.query_mut() = "   \t  ".into();
    assert!(view.has_query());
    assert!(view.sync());
    assert_eq!(view.summary().matched_count, 7);
    assert_eq!(view.summary().matched_bytes, 13_500);

    // Non-matching query yields zero matches while preserving totals.
    *view.query_mut() = "no-such-attachment".into();
    assert!(view.sync());
    assert!(view.visible_indices().is_empty());
    assert_eq!(view.summary(), MatchSummary { matched_count: 0, total_count: 7, matched_bytes: 0, total_bytes: 13_500 });
}

#[test]
fn clear_control_clears_query_and_preserves_sort_order() {
    let items = [("small.txt", 10), ("large.bin", 5_000), ("medium.pdf", 500)];
    let mut view = AttachmentView::default();
    view.load(items);

    view.set_sort(SortOrder::SizeDesc);
    *view.query_mut() = "small".into();
    assert!(view.sync());
    assert_eq!(view.visible_indices(), &[0]);
    assert!(view.has_query());

    view.clear_query();
    assert!(!view.has_query());
    assert_eq!(view.sort(), SortOrder::SizeDesc);
    assert!(view.sync());
    assert_eq!(view.visible_indices(), &[1, 2, 0]);
    assert_eq!(view.summary(), MatchSummary { matched_count: 3, total_count: 3, matched_bytes: 5_510, total_bytes: 5_510 });
}

#[test]
fn sorting_all_orders_and_deterministic_tie_breaking() {
    // Verify all sort orders have unique non-empty display labels.
    let labels: HashSet<&str> = SortOrder::ALL.into_iter().map(SortOrder::label).collect();
    assert_eq!(labels.len(), SortOrder::ALL.len());
    assert!(labels.iter().all(|label| !label.is_empty()));

    let items = [
        ("report.pdf", 200), // 0: lowercase, size 200
        ("Report.pdf", 200), // 1: capitalized, size 200
        ("report.pdf", 100), // 2: lowercase, size 100
        ("alpha.txt", 200),  // 3: size 200
        ("zeta.zip", 50),    // 4: size 50
        ("report.pdf", 200), // 5: exact duplicate of index 0
    ];
    let mut view = AttachmentView::default();
    view.load(items);

    // Default is NameAsc: alpha, Report (ASCII 'R' < 'r'), report(100), report(200)#0, report(200)#5, zeta.
    assert_eq!(view.sort(), SortOrder::NameAsc);
    assert_eq!(view.visible_indices(), &[3, 1, 2, 0, 5, 4]);

    // NameDesc: zeta, report(100), report(200)#0, report(200)#5, Report(200), alpha.
    view.set_sort(SortOrder::NameDesc);
    assert!(view.sync());
    assert_eq!(view.visible_indices(), &[4, 2, 0, 5, 1, 3]);

    // SizeDesc: size 200 group ordered alphabetically with deterministic ties (alpha, Report, report#0, report#5), then 100, then 50.
    view.set_sort(SortOrder::SizeDesc);
    assert!(view.sync());
    assert_eq!(view.visible_indices(), &[3, 1, 0, 5, 2, 4]);

    // SizeAsc: 50, 100, then size 200 group ordered alphabetically with deterministic ties.
    view.set_sort(SortOrder::SizeAsc);
    assert!(view.sync());
    assert_eq!(view.visible_indices(), &[4, 2, 3, 1, 0, 5]);
}

#[test]
fn byte_totals_use_saturating_math() {
    let items = [("huge-a.bin", u64::MAX), ("huge-b.bin", 1_024), ("small.txt", 42)];
    let mut view = AttachmentView::default();
    view.load(items);

    assert_eq!(view.summary(), MatchSummary { matched_count: 3, total_count: 3, matched_bytes: u64::MAX, total_bytes: u64::MAX });

    // Matching only the overflowing subset still saturates safely.
    *view.query_mut() = "huge".into();
    assert!(view.sync());
    assert_eq!(view.summary(), MatchSummary { matched_count: 2, total_count: 3, matched_bytes: u64::MAX, total_bytes: u64::MAX });

    // Matching only the non-overflowing file reports exact filtered bytes.
    *view.query_mut() = "small".into();
    assert!(view.sync());
    assert_eq!(view.summary(), MatchSummary { matched_count: 1, total_count: 3, matched_bytes: 42, total_bytes: u64::MAX });
}

#[test]
fn query_input_is_bounded_on_unicode_char_boundaries() {
    let exact = "é".repeat(MAX_QUERY_CHARS);
    let matching_name = format!("{exact}_tail.pdf");
    let overlong = format!("{exact}📎extra_ignored");

    let mut view = AttachmentView::default();
    view.load([(matching_name.as_str(), 128), ("other.pdf", 64)]);

    *view.query_mut() = overlong;
    assert!(view.sync());
    assert_eq!(view.query_mut().chars().count(), MAX_QUERY_CHARS);
    assert_eq!(view.query_mut().as_str(), exact.as_str());
    assert_eq!(view.visible_indices(), &[0]);

    // Pasting another overlong string with the same bounded prefix clamps cleanly and reuses the cache.
    *view.query_mut() = format!("{exact}🚀🚀🚀");
    assert!(!view.sync());
    assert_eq!(view.query_mut().chars().count(), MAX_QUERY_CHARS);
    assert_eq!(view.visible_indices(), &[0]);
}

#[test]
fn reset_on_close_and_new_message_manifest() {
    let mut view = AttachmentView::default();
    view.load([("b.pdf", 200), ("a.pdf", 100)]);

    *view.query_mut() = "b".into();
    view.set_sort(SortOrder::SizeDesc);
    assert!(view.sync());
    assert_eq!(view.visible_indices(), &[0]);

    // Loading a new message manifest resets query and sort controls.
    view.load([("doc-2.txt", 50), ("doc-1.txt", 75)]);
    assert!(!view.has_query());
    assert_eq!(view.sort(), SortOrder::NameAsc);
    assert_eq!(view.visible_indices(), &[1, 0]);
    assert_eq!(view.summary(), MatchSummary { matched_count: 2, total_count: 2, matched_bytes: 125, total_bytes: 125 });

    // Explicit reset (dialog close) clears controls, results and totals.
    *view.query_mut() = "doc".into();
    view.set_sort(SortOrder::NameDesc);
    assert!(view.sync());
    view.reset();
    assert!(!view.has_query());
    assert_eq!(view.sort(), SortOrder::NameAsc);
    assert!(view.visible_indices().is_empty());
    assert_eq!(view.summary(), MatchSummary::default());
}

#[test]
fn empty_manifest_and_idle_frame_caching() {
    let mut view = AttachmentView::default();
    view.load(std::iter::empty::<(&str, u64)>());
    assert!(view.visible_indices().is_empty());
    assert_eq!(view.summary(), MatchSummary::default());
    assert!(!view.sync());

    view.load([("b.txt", 20), ("a.txt", 10)]);
    // Already synced by load(); idle frames perform no recomputation.
    assert!(!view.sync());
    assert!(!view.sync());

    // Setting the same sort order is a no-op.
    view.set_sort(SortOrder::NameAsc);
    assert!(!view.sync());

    // Changing sort recomputes once, then stabilizes.
    view.set_sort(SortOrder::SizeDesc);
    assert!(view.sync());
    assert!(!view.sync());
    assert_eq!(view.visible_indices(), &[0, 1]);
}
