// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

use super::summary_controls;
use egui_kittest::kittest::Queryable as _;

#[test]
fn collapse_is_specific_to_the_message_and_open_mailbox() {
    let mut w = egui_kittest::Harness::builder()
        .with_context_setup(crate::theme::install_fonts)
        .with_accessibility_check(false)
        .with_size(egui::vec2(360., 180.))
        .build_ui_state(|ui, key: &mut (u64, u64)| summary_controls(ui, key.0, key.1, "Saved note"), (1, 2));
    assert!(w.query_by_label("Saved note").is_some());
    w.get_by_label(tl!("Collapse")).click();
    w.run_steps(3);
    assert!(w.query_by_label("Saved note").is_none());
    *w.state_mut() = (1, 3);
    w.run_steps(2);
    assert!(w.query_by_label("Saved note").is_some());
    *w.state_mut() = (2, 2);
    w.run_steps(2);
    assert!(w.query_by_label("Saved note").is_some());
    *w.state_mut() = (1, 2);
    w.run_steps(2);
    assert!(w.query_by_label("Saved note").is_none());
    w.get_by_label(tl!("Expand")).click();
    w.run_steps(3);
    assert!(w.query_by_label("Saved note").is_some());
}

#[test]
fn copy_summary_requires_a_click_and_is_bounded_at_unicode_scalar_boundary() {
    let mut w = egui_kittest::Harness::builder()
        .with_context_setup(crate::theme::install_fonts)
        .with_accessibility_check(false)
        .allow_missing_glyphs()
        .with_size(egui::vec2(360., 180.))
        .build_ui_state(|ui, source: &mut String| summary_controls(ui, 1, 2, source), "é".repeat(4001));
    let clipboard = |w: &egui_kittest::Harness<'_, String>| {
        w.output().platform_output.commands.iter().find_map(|command| match command {
            egui::OutputCommand::CopyText(text) => Some(text.to_owned()),
            _ => None,
        })
    };
    assert!(clipboard(&w).is_none());
    w.get_by_label(tl!("Copy summary")).click();
    let copied = (0..5).find_map(|_| {
        w.step();
        clipboard(&w)
    });
    assert_eq!(copied, Some("é".repeat(4000)));
}
