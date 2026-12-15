// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Timing, privacy, suppression and preference roundtrip tests for mail row summary hover.

use std::time::Duration;

use egui::{Event, Id as EguiId, Modifiers, MouseWheelSource, MouseWheelUnit, PointerButton, Pos2, Rect, TouchPhase, pos2, vec2};
use egui_kittest::kittest::Queryable as _;
use mailcraft_engine::Session;
use mailcraft_model::{Attachment, ContentRef, Id, KeptBody, Original};
use serde_json::json;

use super::MessageDrag;
use super::summary_hover::{
    Decision, HoverKey, HoverState, RectKey, ScopeKey, current_state, format_summary, is_eligible, place_popover, step_timer,
};
use crate::message_activity::MessageActivity;
use crate::{MailApp, Services, UiState};

const NOW: i64 = 1_791_993_600;

type Window = egui_kittest::Harness<'static, MailApp>;

fn build_window() -> Window {
    let mut app = MailApp::new(Session::at(mailcraft_engine::sample::mailbox(NOW, 0), NOW, 0), Services::default());
    app.autosave = false;
    app.session.driver.set_auto_sync(false);
    app.session.prefs.mark_read_on_open = false;
    let mut w = egui_kittest::Harness::builder()
        .with_accessibility_check(false)
        .allow_missing_glyphs()
        .with_size(vec2(1280.0, 900.0))
        .with_step_dt(0.1)
        .build_ui_state(
            |ui, app: &mut MailApp| {
                let ctx = ui.ctx().clone();
                app.logic(&ctx);
                app.ui(ui);
            },
            app,
        );
    w.run_steps(4);
    let _ = w.state_mut().execute("ui.dismissReminder", json!({"all": true}));
    let _ = w.state_mut().execute("view.conversations", json!({"value": false}));
    w.run_steps(3);
    w
}

fn visible_rows(w: &mut Window) -> Vec<(Id, Rect)> {
    let rows = w.state_mut().session.rows();
    rows.iter().filter_map(|r| w.state().hit.rect("message", r.id).map(|rect| (r.id, rect))).collect()
}

fn clean_point(rect: Rect) -> Pos2 {
    pos2(rect.min.x + (rect.width() * 0.45).max(40.0), rect.center().y)
}

fn hover_steps(w: &mut Window, pos: Pos2, steps: usize) {
    w.event(Event::PointerMoved(pos));
    for _ in 0..steps {
        w.step();
    }
}

fn click(w: &mut Window, pos: Pos2) {
    w.event(Event::PointerMoved(pos));
    w.step();
    for pressed in [true, false] {
        w.event(Event::PointerButton { pos, button: PointerButton::Primary, pressed, modifiers: Modifiers::NONE });
        w.step();
    }
    w.run_steps(2);
}

#[test]
fn timer_requires_500ms_continuous_hover_and_resets_on_gaps_or_key_changes() {
    let scope = ScopeKey { opening: 1, folder: 2, list: EguiId::unique("list") };
    let rect = RectKey::from_rect(Rect::from_min_size(pos2(10.0, 100.0), vec2(320.0, 72.0)));
    let key = HoverKey { scope, message: 42, copy: 0, rect };

    let (st, dec) = step_timer(HoverState::default(), key, 10.000, 1, 0.0, true);
    assert_eq!(dec, Decision::Wait(Duration::from_millis(500)));
    assert!(!st.open);

    let (st, dec) = step_timer(st, key, 10.250, 2, 0.0, true);
    assert_eq!(dec, Decision::Wait(Duration::from_millis(250)));
    assert!(!st.open);

    let (st, dec) = step_timer(st, key, 10.499, 3, 0.0, true);
    assert_eq!(dec, Decision::Wait(Duration::from_millis(1)));
    assert!(!st.open);

    let (open_st, dec) = step_timer(st, key, 10.500, 4, 0.0, true);
    assert_eq!(dec, Decision::Open);
    assert!(open_st.open);

    // No-content hover starts timing in Idle (no repaint) and counts toward 500ms when job arrives at 450ms.
    let (idle_start, dec) = step_timer(HoverState::default(), key, 20.000, 10, 0.0, false);
    assert_eq!(dec, Decision::Idle);
    assert!(!idle_start.open);
    let (late_job, dec) = step_timer(idle_start, key, 20.450, 11, 0.0, true);
    assert_eq!(dec, Decision::Wait(Duration::from_millis(50)));
    assert!(!late_job.open);
    let (late_open, dec) = step_timer(late_job, key, 20.500, 12, 0.0, true);
    assert_eq!(dec, Decision::Open);
    assert!(late_open.open);
    // Cancellation closes popover while preserving started_at for the same hovered row.
    let (cancelled, dec) = step_timer(late_open, key, 20.600, 13, 0.0, false);
    assert_eq!(dec, Decision::Idle);
    assert!(!cancelled.open);
    assert_eq!(cancelled.started_at, 20.000);
    let (reopened, dec) = step_timer(cancelled, key, 20.650, 14, 0.0, true);
    assert_eq!(dec, Decision::Open);
    assert!(reopened.open);

    // A frame discontinuity (e.g. lock shield or hidden tab) resets the timer.
    let (gap_st, dec) = step_timer(open_st, key, 10.600, 6, 0.0, true);
    assert_eq!(dec, Decision::Wait(Duration::from_millis(500)));
    assert!(!gap_st.open);

    // Changing mailbox/session, folder, message or row rect resets the timer.
    let shifted = HoverKey { rect: RectKey::from_rect(Rect::from_min_size(pos2(10.0, 110.0), vec2(320.0, 72.0))), ..key };
    let other_msg = HoverKey { message: 99, ..key };
    let other_opening = HoverKey { scope: ScopeKey { opening: 2, ..scope }, ..key };
    let other_folder = HoverKey { scope: ScopeKey { folder: 3, ..scope }, ..key };
    for changed in [shifted, other_msg, other_opening, other_folder] {
        let (next, dec) = step_timer(open_st, changed, 10.550, 5, 0.0, true);
        assert_eq!(dec, Decision::Wait(Duration::from_millis(500)));
        assert!(!next.open);
    }

    // Backwards clock jumps never panic and restart cleanly.
    let (rewound, dec) = step_timer(open_st, key, 9.0, 5, 0.0, true);
    assert_eq!(dec, Decision::Wait(Duration::from_millis(500)));
    assert!(!rewound.open);
}

#[test]
fn format_summary_preserves_multiline_notes_and_bounds_length() {
    let note = "  Line one\r\nLine two\rLine three\x07\titem  ";
    assert_eq!(format_summary(note), "Line one\nLine two\nLine three\titem");

    let huge = "a".repeat(5000);
    let formatted = format_summary(&huge);
    assert_eq!(formatted.chars().count(), 4001);
    assert!(formatted.ends_with('…'));
}

#[test]
fn place_popover_stays_bounded_in_ltr_rtl_and_full_width_layouts() {
    let screen = Rect::from_min_size(pos2(0.0, 0.0), vec2(1280.0, 800.0));
    let left_row = Rect::from_min_size(pos2(230.0, 120.0), vec2(360.0, 72.0));
    let ltr = place_popover(left_row, screen, 360.0, 180.0, 280.0, false);
    assert!(ltr.pos.x > left_row.max.x);
    assert!(ltr.pos.x + ltr.width <= screen.max.x);

    let right_row = Rect::from_min_size(pos2(700.0, 120.0), vec2(360.0, 72.0));
    let rtl = place_popover(right_row, screen, 360.0, 180.0, 280.0, true);
    assert!(rtl.pos.x + rtl.width < right_row.min.x);
    assert!(rtl.pos.x >= screen.min.x);

    let full_row = Rect::from_min_size(pos2(20.0, 720.0), vec2(1240.0, 72.0));
    let fallback = place_popover(full_row, screen, 360.0, 180.0, 280.0, false);
    assert!(fallback.pos.y + 40.0 <= full_row.min.y || fallback.pos.y >= full_row.max.y);
    assert!(fallback.pos.x >= screen.min.x && fallback.pos.x + fallback.width <= screen.max.x);
}

#[test]
fn hover_shows_full_multiline_summary_after_500ms_without_selecting_or_generating() {
    let mut w = build_window();
    let rows = visible_rows(&mut w);
    assert!(rows.len() >= 2);
    let (id_a, _) = rows[0];
    let (id_b, _) = rows[1];

    w.state_mut().execute("mail.select", json!({"id": id_b})).unwrap();
    let long_note = format!("Decision: ship Friday\nNotes:\n{}\nFinal checklist item", "Detailed context line.\n".repeat(25));
    {
        let m = w.state_mut().session.mailbox.message_mut(id_a).unwrap();
        m.read = false;
        m.list_summary = Some(long_note);
    }
    w.state_mut().session.mailbox_changed();
    w.run_steps(8);

    // Move onto row A and advance 400ms: not open yet, repaint requested.
    let rect_a = w.state().hit.rect("message", id_a).expect("row A visible");
    let at = clean_point(rect_a);
    hover_steps(&mut w, at, 1);
    let started = current_state(&w.ctx).expect("hover timer started on row A");
    assert_eq!(started.key.map(|k| k.message), Some(id_a));
    assert!(!started.open);

    w.run_steps(4);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
    assert!(w.ctx.has_requested_repaint());
    assert_eq!(current_state(&w.ctx).map(|s| s.started_at), Some(started.started_at));

    // Reach 500ms continuous hover: popover opens with full multiline notes.
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some(), "popover opened after 500ms");
    // egui Area sizes on its first frame; step once before checking final dimensions and accessibility labels.
    w.step();
    let popover = w.state().hit.rect("summaryHoverPopover", id_a).expect("popover sized after opening");
    assert!(popover.width() <= 425.0 && popover.height() <= 290.0);
    assert!(w.query_by_label_contains("Decision: ship Friday").is_some());

    // Moving within the same row keeps the popover open without flicker.
    hover_steps(&mut w, at + vec2(20.0, 8.0), 2);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some());

    // Moving into the popover keeps it open and allows wheel scrolling inside it.
    let inside_pop = popover.center();
    w.event(Event::PointerMoved(inside_pop));
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some());
    w.event(Event::MouseWheel {
        unit: MouseWheelUnit::Point,
        delta: vec2(0.0, -80.0),
        phase: TouchPhase::Move,
        modifiers: Modifiers::NONE,
        source: MouseWheelSource::Unknown,
    });
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some());

    // Hover never selected, marked read, opened or queued summary generation.
    assert_eq!(w.state().session.sel.messages, vec![id_b]);
    assert!(!w.state().session.mailbox.message(id_a).unwrap().read);
    let queued = w.ctx.data(|d| d.get_temp::<Vec<u64>>(EguiId::unique("personal-list-visible")));
    assert!(queued.is_none_or(|ids| !ids.contains(&id_a)));
}

#[test]
fn hover_resets_on_scroll_drag_leave_switch_lock_and_disabled() {
    let mut w = build_window();
    let rows = visible_rows(&mut w);
    assert!(rows.len() >= 2);
    let (id_a, _) = rows[0];
    let (id_b, _) = rows[1];

    w.state_mut().session.mailbox.message_mut(id_a).unwrap().list_summary = Some("Summary A".into());
    w.state_mut().session.mailbox.message_mut(id_b).unwrap().list_summary = Some("Summary B".into());
    w.state_mut().session.mailbox_changed();
    w.run_steps(2);

    let open_a = |w: &mut Window| {
        let rect = w.state().hit.rect("message", id_a).expect("row A visible");
        hover_steps(w, clean_point(rect), 7);
        assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some(), "popover should be open");
    };

    // Scroll outside popover resets immediately.
    open_a(&mut w);
    w.event(Event::MouseWheel {
        unit: MouseWheelUnit::Point,
        delta: vec2(0.0, 40.0),
        phase: TouchPhase::Move,
        modifiers: Modifiers::NONE,
        source: MouseWheelSource::Unknown,
    });
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
    assert!(current_state(&w.ctx).is_none());

    // Drag resets immediately.
    open_a(&mut w);
    egui::DragAndDrop::set_payload(&w.ctx, MessageDrag(vec![id_a]));
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
    egui::DragAndDrop::clear_payload(&w.ctx);
    w.step();

    // Pointer leave resets immediately.
    open_a(&mut w);
    w.event(Event::PointerGone);
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
    assert!(current_state(&w.ctx).is_none());

    // Switching to another message closes A and restarts the 500ms timer for B.
    open_a(&mut w);
    let rect_b = w.state().hit.rect("message", id_b).expect("row B visible");
    hover_steps(&mut w, clean_point(rect_b), 2);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
    assert!(w.state().hit.rect("summaryHoverPopover", id_b).is_none());
    hover_steps(&mut w, clean_point(rect_b), 6);
    assert!(w.state().hit.rect("summaryHoverPopover", id_b).is_some());

    // Lock flag resets immediately.
    open_a(&mut w);
    w.ctx.data_mut(|d| d.insert_temp(EguiId::unique("personal-lock"), true));
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
    w.ctx.data_mut(|d| d.remove::<bool>(EguiId::unique("personal-lock")));
    w.step();

    // Window focus loss resets immediately.
    open_a(&mut w);
    w.event(Event::WindowFocused(false));
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
    w.event(Event::WindowFocused(true));
    w.step();

    // Disabling the preference resets immediately and stays off.
    open_a(&mut w);
    w.state_mut().ui.summary_hover = false;
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
    let rect_a = w.state().hit.rect("message", id_a).expect("row A visible");
    hover_steps(&mut w, clean_point(rect_a), 7);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
}

#[test]
fn hover_is_suppressed_over_interactive_row_tools() {
    let mut w = build_window();
    let rows = visible_rows(&mut w);
    let (id_a, rect_a) = rows[0];
    w.state_mut().session.mailbox.message_mut(id_a).unwrap().list_summary = Some("Row summary text".into());
    w.state_mut().session.mailbox_changed();
    w.run_steps(2);

    let read_strip = w.state().hit.rect("messageRead", id_a).expect("read strip");
    hover_steps(&mut w, read_strip.center(), 7);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());

    // Open on clean area, then move to quick delete button -> closes immediately.
    hover_steps(&mut w, clean_point(rect_a), 7);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some());
    let delete_btn = w.state().hit.rect("messageDelete", id_a).expect("delete quick action");
    hover_steps(&mut w, delete_btn.center(), 2);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
}

#[test]
fn pending_spinner_shows_only_while_generating_summary_for_this_message() {
    let mut w = build_window();
    let rows = visible_rows(&mut w);
    assert!(rows.len() >= 2);
    let (id_a, rect_a) = rows[0];
    let (id_b, _) = rows[1];

    w.state_mut().session.mailbox.message_mut(id_a).unwrap().list_summary = None;
    w.state_mut().session.mailbox_changed();
    w.run_steps(2);

    // No saved text and no activity: nothing opens.
    hover_steps(&mut w, clean_point(rect_a), 7);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());

    // Other activity on A or summary activity on B: nothing opens on A.
    let mut other_activity = MessageActivity::default();
    other_activity.report(id_a, "Rewriting message");
    other_activity.report(id_b, MessageActivity::GENERATING_SUMMARY);
    other_activity.publish(&w.ctx);
    hover_steps(&mut w, clean_point(rect_a), 7);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());

    // Actual summary job pending for A: opens after 500ms with translated label.
    let mut pending = MessageActivity::default();
    pending.report(id_a, MessageActivity::GENERATING_SUMMARY);
    pending.publish(&w.ctx);
    hover_steps(&mut w, clean_point(rect_a), 7);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some());
    assert!(w.query_by_label(tl!("Generating summary…")).is_some());

    // Once job stops without saved summary, popover closes immediately.
    MessageActivity::default().publish(&w.ctx);
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
}

#[test]
fn delayed_job_and_saved_text_reuse_initial_row_hover_timer_and_close_on_cancel() {
    let mut w = build_window();
    let rows = visible_rows(&mut w);
    let (id_a, rect_a) = rows[0];

    w.state_mut().session.mailbox.message_mut(id_a).unwrap().list_summary = None;
    w.state_mut().session.mailbox_changed();
    w.run_steps(2);

    // Hover for 400ms before any summary job starts: no popover shown, timer tracked in Idle.
    hover_steps(&mut w, clean_point(rect_a), 5);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
    let tracked_start = current_state(&w.ctx).expect("timer tracked while hovering eligible row").started_at;
    assert!(!current_state(&w.ctx).unwrap().open);

    // A pending summary job starts 400ms after hover began (e.g. after list settle).
    // One more 100ms step reaches 500ms total and opens without restarting the delay.
    let mut pending = MessageActivity::default();
    pending.report(id_a, MessageActivity::GENERATING_SUMMARY);
    pending.publish(&w.ctx);
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some());
    assert_eq!(current_state(&w.ctx).unwrap().started_at, tracked_start);
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some());
    assert!(w.query_by_label(tl!("Generating summary…")).is_some());
    assert_eq!(current_state(&w.ctx).unwrap().started_at, tracked_start);

    // Job cancellation closes the popover while preserving the timer for this row.
    MessageActivity::default().publish(&w.ctx);
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
    assert_eq!(current_state(&w.ctx).unwrap().started_at, tracked_start);
    assert!(!current_state(&w.ctx).unwrap().open);

    // Saved summary arriving while still hovering opens immediately on the next frame.
    w.state_mut().session.mailbox.message_mut(id_a).unwrap().list_summary = Some("Arrived after settle".into());
    w.state_mut().session.mailbox_changed();
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some());
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some());
    assert!(w.query_by_label_contains("Arrived after settle").is_some());
}

#[test]
fn privacy_guards_block_protected_and_excluded_messages_without_caching_text() {
    let mut w = build_window();
    let rows = visible_rows(&mut w);
    let (id_a, rect_a) = rows[0];
    let sender = w.state().session.mailbox.message(id_a).unwrap().from.email.clone();

    w.state_mut().session.mailbox.message_mut(id_a).unwrap().list_summary = Some("Private note".into());
    w.state_mut().session.mailbox_changed();
    w.run_steps(2);

    // Open popover, then exclude sender -> closes immediately.
    hover_steps(&mut w, clean_point(rect_a), 7);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some());
    w.state_mut().ui.never_scan.add(&sender).unwrap();
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
    w.state_mut().ui.never_scan.remove(&sender);

    // Protected variants are never eligible even with saved summary or pending activity.
    let base = w.state().session.mailbox.message(id_a).unwrap().clone();
    assert!(is_eligible(w.state(), &base));

    let mut draft = base.clone();
    draft.draft = true;
    assert!(!is_eligible(w.state(), &draft));

    let mut sealed = base.clone();
    sealed.parts_sealed = true;
    assert!(!is_eligible(w.state(), &sealed));

    let mut with_original = base.clone();
    with_original.original = Original::new(b"Content-Type: application/pkcs7-mime\r\n\r\nx".to_vec());
    assert!(!is_eligible(w.state(), &with_original));

    let mut protected_att = base.clone();
    protected_att.attachments.push(Attachment::new("smime.p7m", "application/pkcs7-mime", vec![1]));
    assert!(!is_eligible(w.state(), &protected_att));

    let mut kept_body = base.clone();
    kept_body.body.text.clear();
    kept_body.kept = Some(Box::new(KeptBody { text: Some(ContentRef { sha256: [1; 32], len: 128 }), ..Default::default() }));
    assert!(kept_body.body_is_kept());
    assert!(!is_eligible(w.state(), &kept_body));

    let mut failed_kept = base.clone();
    failed_kept.kept = Some(Box::new(KeptBody { failed: true, ..Default::default() }));
    assert!(!is_eligible(w.state(), &failed_kept));

    // Clearing list_summary while open immediately removes the popover (no cached text).
    hover_steps(&mut w, clean_point(rect_a), 7);
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_some());
    w.state_mut().session.mailbox.message_mut(id_a).unwrap().list_summary = None;
    w.state_mut().session.mailbox_changed();
    w.step();
    assert!(w.state().hit.rect("summaryHoverPopover", id_a).is_none());
}

#[test]
fn summary_hover_pref_defaults_true_roundtrips_and_toggles_in_options() {
    assert!(UiState::default().summary_hover);

    // Older ui.json without summaryHover keeps default true; invalid type falls back safely.
    let legacy: UiState = serde_json::from_value(json!({"theme": "dark"})).unwrap();
    assert!(legacy.summary_hover);
    let malformed: UiState = serde_json::from_value(json!({"summaryHover": "yes"})).unwrap();
    assert!(malformed.summary_hover);

    let mut w = build_window();
    w.state_mut().execute("ui.backstage", json!({"value": true, "page": "options"})).unwrap();
    w.run_steps(4);

    let rect = w.state().hit.rect("optionSummaryHover", 0).expect("summary hover checkbox in File > Options > Mail");
    assert!(w.state().ui.summary_hover);
    click(&mut w, pos2(rect.min.x + 10.0, rect.center().y));
    assert!(!w.state().ui.summary_hover);

    // Roundtrip false through prefs() -> JSON -> UiState -> apply_prefs().
    let saved_false = serde_json::to_value(w.state().prefs()).unwrap();
    assert_eq!(saved_false["summaryHover"], false);
    let decoded_false: UiState = serde_json::from_value(saved_false).unwrap();
    assert!(!decoded_false.summary_hover);

    let mut restored = MailApp::new(Session::at(mailcraft_engine::sample::mailbox(NOW, 0), NOW, 0), Services::default());
    restored.apply_prefs(decoded_false);
    assert!(!restored.ui.summary_hover);
    assert!(!restored.prefs().summary_hover);

    // Toggle back on in File > Options > Mail and roundtrip true.
    let rect = w.state().hit.rect("optionSummaryHover", 0).expect("summary hover checkbox");
    click(&mut w, pos2(rect.min.x + 10.0, rect.center().y));
    assert!(w.state().ui.summary_hover);
    let saved_true = serde_json::to_value(w.state().prefs()).unwrap();
    assert_eq!(saved_true["summaryHover"], true);
    let decoded_true: UiState = serde_json::from_value(saved_true).unwrap();
    restored.apply_prefs(decoded_true);
    assert!(restored.ui.summary_hover);
    assert!(restored.prefs().summary_hover);
}
