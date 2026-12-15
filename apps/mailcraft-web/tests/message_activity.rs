// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use mailcraft_ui_egui::message_activity::MessageActivity;

#[test]
fn one_spinner_for_overlapping_jobs_and_no_stale_rows() {
    let ctx = egui::Context::default();
    let mut frame = MessageActivity::default();
    frame.report(7, "Filtering");
    frame.report(7, "Summarizing");
    frame.report(8, "Filtering");
    frame.report(0, "Ignored");
    frame.publish(&ctx);
    assert_eq!(MessageActivity::tooltip(&ctx, &[7, 8]).as_deref(), Some("Filtering\nSummarizing"));
    assert_eq!(MessageActivity::tooltip(&ctx, &[8]).as_deref(), Some("Filtering"));
    assert!(MessageActivity::tooltip(&ctx, &[0, 9]).is_none());
    let mut next = MessageActivity::default();
    next.report(7, "Summarizing");
    next.publish(&ctx);
    assert_eq!(MessageActivity::tooltip(&ctx, &[7, 8]).as_deref(), Some("Summarizing"));
    assert!(MessageActivity::tooltip(&ctx, &[8]).is_none());
    MessageActivity::default().publish(&ctx);
    assert!(MessageActivity::tooltip(&ctx, &[7, 8]).is_none());
}
