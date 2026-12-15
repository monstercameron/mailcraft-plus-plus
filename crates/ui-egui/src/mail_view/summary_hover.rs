// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Delayed hover popover for saved message summaries in the message list.
//!
//! Hovering a row never triggers summary generation, selection, read marks or
//! opening. No private summary text is cached in `egui::Context` data; the
//! popover reads the live saved `Message::list_summary` (or active
//! `MessageActivity` summary job) on each frame it renders.

use std::time::Duration;

use egui::{Context, Id as EguiId, LayerId, Margin, Order, Pos2, Rect, RichText, Sense, Stroke, Ui, pos2, vec2};
use mailcraft_model::{Id, Message};

use crate::MailApp;
use crate::message_activity::MessageActivity;
use crate::theme::{Tokens, regular, semibold};

/// Continuous hover time before the summary popover appears.
pub(crate) const HOVER_DELAY_SECS: f64 = 0.5;

/// Maximum characters shown in the hover popover (matching reading-pane summary bounds).
const MAX_SUMMARY_CHARS: usize = 4000;
const MIN_WIDTH: f32 = 200.0;
const PREFERRED_WIDTH: f32 = 360.0;
const MAX_WIDTH: f32 = 420.0;
const MAX_HEIGHT: f32 = 280.0;
const SIDE_GAP: f32 = 6.0;
const SCREEN_MARGIN: f32 = 8.0;
const INNER_PAD_X: f32 = 12.0;
const INNER_PAD_Y: f32 = 10.0;
const TEXT_SIZE: f32 = 12.5;
const HEADER_H: f32 = 22.0;
const SCROLL_BAR_SLOP: f32 = 14.0;
const SPINNER_SIZE: f32 = 14.0;

/// Mailbox, folder and list identity: a row id is only meaningful inside one opening.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) struct ScopeKey {
    pub opening: u64,
    pub folder: Id,
    pub list: EguiId,
}

/// Quantized row bounds so layout shifts and scrolling reset the hover timer without
/// reacting to sub-pixel jitter.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) struct RectKey {
    min_x: i32,
    min_y: i32,
    max_x: i32,
    max_y: i32,
}

impl RectKey {
    pub(crate) fn from_rect(rect: Rect) -> Self {
        Self { min_x: quantize(rect.min.x), min_y: quantize(rect.min.y), max_x: quantize(rect.max.x), max_y: quantize(rect.max.y) }
    }
}

fn quantize(v: f32) -> i32 {
    if v.is_finite() { v.round().clamp(-1_000_000.0, 1_000_000.0) as i32 } else { 0 }
}

/// Stable identity for a hover timer: mailbox/session, message row and screen rect.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) struct HoverKey {
    pub scope: ScopeKey,
    pub message: Id,
    pub copy: u16,
    pub rect: RectKey,
}

/// Frame-to-frame hover timer state. Intentionally `Copy` so private message text
/// can never be cached inside `egui::Context` temporary data.
#[derive(Clone, Copy, Debug, Default)]
pub(crate) struct HoverState {
    pub key: Option<HoverKey>,
    pub started_at: f64,
    pub last_frame: u64,
    pub list_scroll_y: f32,
    pub popover_rect: Option<Rect>,
    pub open: bool,
}

/// Pure timer decision for a single continuous hover frame.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum Decision {
    /// Track timing for an eligible hovered row without showing a popover or scheduling repaints.
    Idle,
    Wait(Duration),
    Open,
}

/// Computed popover placement in screen coordinates.
#[derive(Clone, Copy, Debug)]
pub(crate) struct Placement {
    pub pos: Pos2,
    pub width: f32,
    pub scroll_max_h: f32,
}

fn state_slot() -> EguiId {
    EguiId::unique("mail-summary-hover-state")
}

pub(crate) fn popover_id() -> EguiId {
    EguiId::unique("mail-summary-hover-popover")
}

/// Immediately discard any pending hover timer and close the popover.
pub(crate) fn reset(ctx: &Context) {
    ctx.data_mut(|d| {
        d.remove::<HoverState>(state_slot());
    });
}

/// Whether `m` may display a summary hover popover (matches web summary generation guards
/// plus decrypted-view and `never_scan` exclusions).
pub(crate) fn is_eligible(app: &MailApp, m: &Message) -> bool {
    !app.ui.scan_excluded(m)
        && !m.draft
        && !m.parts_sealed
        && !m.has_original()
        && !m.looks_protected()
        && !m.body_is_kept()
        && !m.kept.as_ref().is_some_and(|k| k.failed)
        && !app.session.is_decrypted_view(m)
        && app.session.row_view(m).is_none()
}

/// Non-empty saved summary text on `m`, preserving multiline notes.
pub(crate) fn saved_summary(m: &Message) -> Option<&str> {
    m.list_summary.as_deref().filter(|s| !s.trim().is_empty())
}

/// Normalize line endings, strip unexpected control chars, and cap length cleanly.
pub(crate) fn format_summary(raw: &str) -> String {
    let trimmed = raw.trim();
    let mut out = String::new();
    let mut count = 0usize;
    let mut chars = trimmed.chars().peekable();
    while let Some(ch) = chars.next() {
        if count >= MAX_SUMMARY_CHARS {
            out.push('…');
            break;
        }
        if ch == '\r' {
            if chars.peek() == Some(&'\n') {
                let _ = chars.next();
            }
            out.push('\n');
            count += 1;
        } else if ch == '\n' || ch == '\t' || !ch.is_control() {
            out.push(ch);
            count += 1;
        }
    }
    out
}

/// Advance the hover timer with frame-continuity and clock-safety checks.
pub(crate) fn step_timer(prior: HoverState, key: HoverKey, now: f64, frame: u64, list_scroll_y: f32, has_content: bool) -> (HoverState, Decision) {
    let continuous = prior.key == Some(key) && frame.saturating_sub(prior.last_frame) <= 1;
    let started_at = if continuous && prior.started_at.is_finite() && now >= prior.started_at { prior.started_at } else { now };
    if !has_content {
        let next = HoverState { key: Some(key), started_at, last_frame: frame, list_scroll_y, popover_rect: None, open: false };
        return (next, Decision::Idle);
    }
    let elapsed = (now - started_at).max(0.0);
    if elapsed + 1e-6 >= HOVER_DELAY_SECS {
        let next = HoverState {
            key: Some(key),
            started_at,
            last_frame: frame,
            list_scroll_y,
            popover_rect: if continuous { prior.popover_rect } else { None },
            open: true,
        };
        (next, Decision::Open)
    } else {
        let remaining_ms = ((HOVER_DELAY_SECS - elapsed) * 1000.0 - 1e-6).ceil().clamp(1.0, 500.0) as u64;
        let next = HoverState { key: Some(key), started_at, last_frame: frame, list_scroll_y, popover_rect: None, open: false };
        (next, Decision::Wait(Duration::from_millis(remaining_ms)))
    }
}

/// Place the bounded popover next to `anchor` inside `screen`.
pub(crate) fn place_popover(anchor: Rect, screen: Rect, width: f32, estimated_h: f32, max_h: f32, rtl: bool) -> Placement {
    let usable = screen.shrink(SCREEN_MARGIN);
    let avail_w = usable.width().max(80.0);
    let avail_h = usable.height().max(64.0);
    let width = width.clamp(MIN_WIDTH.min(avail_w), MAX_WIDTH.min(avail_w));
    let max_h = max_h.min(avail_h).max(64.0);
    let est_h = estimated_h.clamp(40.0, max_h);

    let right_x = anchor.max.x + SIDE_GAP;
    let right_room = usable.max.x - right_x;
    let left_room = (anchor.min.x - SIDE_GAP) - usable.min.x;

    let min_side = MIN_WIDTH.min(avail_w);
    let side = if rtl {
        if left_room >= min_side {
            Some(false)
        } else if right_room >= min_side {
            Some(true)
        } else {
            None
        }
    } else if right_room >= min_side {
        Some(true)
    } else if left_room >= min_side {
        Some(false)
    } else {
        None
    };

    if let Some(on_right) = side {
        let room = if on_right { right_room } else { left_room };
        let w = width.min(room.max(80.0));
        let x = if on_right { right_x } else { (anchor.min.x - SIDE_GAP - w).max(usable.min.x) };
        let max_y = (usable.max.y - est_h).max(usable.min.y);
        let y = anchor.min.y.clamp(usable.min.y, max_y);
        let scroll_max_h = (max_h - HEADER_H - 2.0 * INNER_PAD_Y).max(32.0);
        return Placement { pos: pos2(x, y), width: w, scroll_max_h };
    }

    // When the list spans nearly the whole window (e.g. Reading Pane Off), dock flush
    // below or above the row so moving into the popover never crosses a sibling row.
    let w = width.min(avail_w);
    let max_x = (usable.max.x - w).max(usable.min.x);
    let x = (anchor.min.x + 24.0).clamp(usable.min.x, max_x);
    let below_room = (usable.max.y - anchor.max.y).max(0.0);
    let above_room = (anchor.min.y - usable.min.y).max(0.0);
    let (y, cap_h) = if below_room >= est_h || below_room >= above_room {
        let cap = below_room.min(max_h).max(64.0);
        let max_y = (usable.max.y - est_h.min(cap)).max(usable.min.y);
        (anchor.max.y.clamp(usable.min.y, max_y), cap)
    } else {
        let cap = above_room.min(max_h).max(64.0);
        let h = est_h.min(cap);
        ((anchor.min.y - h).clamp(usable.min.y, (usable.max.y - h).max(usable.min.y)), cap)
    };
    let scroll_max_h = (cap_h - HEADER_H - 2.0 * INNER_PAD_Y).max(32.0);
    Placement { pos: pos2(x, y), width: w, scroll_max_h }
}

fn in_bridge(anchor: Rect, popover: Rect, p: Pos2) -> bool {
    if popover.min.x >= anchor.max.x {
        Rect::from_min_max(pos2(anchor.max.x, anchor.min.y), pos2(popover.min.x, anchor.max.y)).contains(p)
    } else if popover.max.x <= anchor.min.x {
        Rect::from_min_max(pos2(popover.max.x, anchor.min.y), pos2(anchor.min.x, anchor.max.y)).contains(p)
    } else if popover.min.y >= anchor.max.y {
        Rect::from_min_max(pos2(anchor.min.x, anchor.max.y), pos2(anchor.max.x, popover.min.y)).contains(p)
    } else if popover.max.y <= anchor.min.y {
        Rect::from_min_max(pos2(anchor.min.x, popover.max.y), pos2(anchor.max.x, anchor.min.y)).contains(p)
    } else {
        false
    }
}

fn locked_or_unfocused(ctx: &Context) -> bool {
    !ctx.input(|i| i.focused)
        || ctx.input(|i| i.events.iter().any(|e| matches!(e, egui::Event::WindowFocused(false))))
        || ctx.data(|d| d.get_temp::<bool>(EguiId::unique("personal-lock"))).unwrap_or(false)
}

fn dragging_payload(ctx: &Context) -> bool {
    egui::DragAndDrop::has_payload_of_type::<super::MessageDrag>(ctx)
        || egui::DragAndDrop::has_payload_of_type::<crate::nav::AccountDrag>(ctx)
        || egui::DragAndDrop::has_payload_of_type::<crate::nav::FolderDrag>(ctx)
}

#[derive(Clone, Copy)]
struct Candidate {
    key: HoverKey,
    visible_rect: Rect,
    layer: LayerId,
}

/// Per-frame collector populated while laying out visible message rows.
pub(crate) struct Collector {
    scope: ScopeKey,
    prior: HoverState,
    hovered: Option<Candidate>,
    tracked: Option<Candidate>,
    suppressed: bool,
}

impl Collector {
    pub(crate) fn begin(ctx: &Context, swipe_scope: crate::swipe::Scope) -> Self {
        let scope = ScopeKey { opening: swipe_scope.opening, folder: swipe_scope.folder, list: swipe_scope.list };
        let frame = ctx.cumulative_frame_nr();
        let stored = ctx.data(|d| d.get_temp::<HoverState>(state_slot())).unwrap_or_default();
        let prior =
            if stored.key.is_some_and(|k| k.scope == scope) && frame.saturating_sub(stored.last_frame) <= 1 { stored } else { HoverState::default() };
        Self { scope, prior, hovered: None, tracked: None, suppressed: false }
    }

    pub(crate) fn note_suppressed(&mut self) {
        self.suppressed = true;
    }

    pub(crate) fn observe(
        &mut self,
        app: &MailApp,
        ui: &Ui,
        m: &Message,
        row_copy: u16,
        row_rect: Rect,
        visible_rect: Rect,
        row_hovered: bool,
        over_tool: bool,
    ) {
        if !app.ui.summary_hover {
            return;
        }
        if over_tool {
            self.suppressed = true;
            return;
        }
        let is_tracked = self.prior.open && self.prior.key.is_some_and(|k| k.message == m.id && k.copy == row_copy);
        if !row_hovered && !is_tracked {
            return;
        }
        if !visible_rect.is_positive() || !is_eligible(app, m) {
            return;
        }
        let key = HoverKey { scope: self.scope, message: m.id, copy: row_copy, rect: RectKey::from_rect(row_rect) };
        let candidate = Candidate { key, visible_rect, layer: ui.layer_id() };
        if row_hovered {
            self.hovered = Some(candidate);
        }
        if self.prior.key == Some(key) {
            self.tracked = Some(candidate);
        }
    }

    pub(crate) fn finish(self, app: &mut MailApp, ui: &Ui, list_scroll_y: f32) {
        let ctx = ui.ctx();
        let now = ctx.input(|i| i.time);
        if !app.ui.summary_hover
            || app.opening.is_some()
            || app.ui.backstage
            || app.data_removed
            || app.dialog.is_some()
            || app.session.view.module != mailcraft_engine::Module::Mail
            || locked_or_unfocused(ctx)
            || egui::Popup::is_any_open(ctx)
            || dragging_payload(ctx)
            || !now.is_finite()
        {
            reset(ctx);
            return;
        }

        let pointer_pos = ctx.pointer_hover_pos();
        let pointer_layer = pointer_pos.and_then(|p| ctx.layer_id_at(p));
        let popover_layer = LayerId::new(Order::Tooltip, popover_id());
        let over_popover = self.prior.open
            && self.prior.popover_rect.is_some_and(|r| pointer_pos.is_some_and(|p| r.contains(p)))
            && pointer_layer.is_none_or(|l| l == popover_layer);

        let press_in_popover =
            self.prior.open && self.prior.popover_rect.is_some_and(|r| ctx.input(|i| i.pointer.press_origin().is_some_and(|p| r.contains(p))));
        let pointer_busy = ctx.dragged_id().is_some() || ctx.input(|i| i.pointer.any_down() || i.pointer.any_pressed());
        if pointer_busy && !(over_popover || press_in_popover) {
            reset(ctx);
            return;
        }

        let list_scrolled = self.prior.key.is_some() && (list_scroll_y - self.prior.list_scroll_y).abs() > 0.5;
        let wheel_outside_popover = !over_popover && ctx.input(|i| i.events.iter().any(|e| matches!(e, egui::Event::MouseWheel { .. })));
        if list_scrolled || wheel_outside_popover {
            reset(ctx);
            return;
        }

        if self.suppressed && !over_popover {
            reset(ctx);
            return;
        }

        let (candidate, on_row) = if let Some(c) = self.hovered
            && pointer_layer.is_none_or(|l| l == c.layer)
        {
            (c, true)
        } else if self.prior.open
            && let Some(c) = self.tracked
            && (over_popover
                || (self.prior.popover_rect.is_some_and(|pr| pointer_pos.is_some_and(|p| in_bridge(c.visible_rect, pr, p)))
                    && pointer_layer.is_none_or(|l| l == c.layer || l == popover_layer)))
        {
            (c, false)
        } else {
            reset(ctx);
            return;
        };

        let Some(m) = app.session.mailbox.messages.get(&candidate.key.message).cloned() else {
            reset(ctx);
            return;
        };
        if !is_eligible(app, &m) {
            reset(ctx);
            return;
        }

        let saved = saved_summary(&m);
        let generating = MessageActivity::is_generating_summary(ctx, m.id);
        let has_content = saved.is_some() || generating;
        if !has_content && !on_row {
            reset(ctx);
            return;
        }

        let frame = ctx.cumulative_frame_nr();
        let (mut next, decision) = step_timer(self.prior, candidate.key, now, frame, list_scroll_y, has_content);
        match decision {
            Decision::Idle => {
                ctx.data_mut(|d| d.insert_temp(state_slot(), next));
            }
            Decision::Wait(wait) => {
                ctx.data_mut(|d| d.insert_temp(state_slot(), next));
                ctx.request_repaint_after(wait);
            }
            Decision::Open => {
                let rect = render_popover(app, ctx, candidate, saved, generating);
                next.popover_rect = Some(rect);
                ctx.data_mut(|d| d.insert_temp(state_slot(), next));
            }
        }
    }
}

fn measure_summary_height(ctx: &Context, text: &str, text_w: f32, t: &Tokens) -> f32 {
    let mut job = egui::text::LayoutJob::single_section(
        text.to_string(),
        egui::text::TextFormat { font_id: regular(TEXT_SIZE), color: t.text, ..Default::default() },
    );
    job.wrap = egui::text::TextWrapping { max_width: text_w.max(40.0), ..Default::default() };
    ctx.fonts_mut(|f| f.layout_job(job).size().y)
}

fn render_popover(app: &mut MailApp, ctx: &Context, candidate: Candidate, saved: Option<&str>, generating: bool) -> Rect {
    let t = Tokens::get(ctx);
    let screen = ctx.content_rect();
    let formatted = saved.map(format_summary);
    let inner_w = (PREFERRED_WIDTH - 2.0 * INNER_PAD_X - SCROLL_BAR_SLOP).max(80.0);
    let est_h = match formatted.as_deref() {
        Some(text) => HEADER_H + 4.0 + measure_summary_height(ctx, text, inner_w, &t) + 2.0 * INNER_PAD_Y + 6.0,
        None => HEADER_H + 2.0 * INNER_PAD_Y + 4.0,
    };
    let width = if formatted.is_some() { PREFERRED_WIDTH } else { MIN_WIDTH };
    let placement = place_popover(candidate.visible_rect, screen, width, est_h, MAX_HEIGHT, crate::rtl::is_rtl());

    let area = egui::Area::new(popover_id()).order(Order::Tooltip).fixed_pos(placement.pos).show(ctx, |ui| {
        egui::Frame::popup(ui.style())
            .fill(t.menu)
            .stroke(Stroke::new(1.0, t.border_strong))
            .corner_radius(f32::from(t.control_radius))
            .inner_margin(Margin::symmetric(INNER_PAD_X as i8, INNER_PAD_Y as i8))
            .show(ui, |ui| {
                let content_w = (placement.width - 2.0 * INNER_PAD_X).max(60.0);
                ui.set_width(content_w);
                ui.set_max_width(content_w);
                match formatted.as_deref() {
                    Some(text) => {
                        ui.horizontal(|ui| {
                            ui.label(RichText::new(tl!("Summary")).font(semibold(TEXT_SIZE)).color(t.text));
                            if generating {
                                ui.add_space(6.0);
                                let (spin, _) = ui.allocate_exact_size(vec2(SPINNER_SIZE, SPINNER_SIZE), Sense::hover());
                                crate::software::spinner_at(ui, spin, Some(t.accent_text));
                                ui.label(RichText::new(tl!("Generating summary…")).font(regular(11.5)).color(t.text_dim));
                            }
                        });
                        ui.add_space(4.0);
                        let scroll_id = ("mail_summary_hover_scroll", candidate.key.scope.opening, candidate.key.message, candidate.key.copy);
                        egui::ScrollArea::vertical().id_salt(scroll_id).max_height(placement.scroll_max_h).auto_shrink([false, true]).show(
                            ui,
                            |ui| {
                                let text_w = (content_w - SCROLL_BAR_SLOP).max(48.0);
                                ui.set_width(text_w);
                                ui.set_max_width(text_w);
                                ui.add(egui::Label::new(RichText::new(text).font(regular(TEXT_SIZE)).color(t.text)).wrap().selectable(false));
                            },
                        );
                    }
                    None => {
                        ui.horizontal(|ui| {
                            let (spin, _) = ui.allocate_exact_size(vec2(SPINNER_SIZE, SPINNER_SIZE), Sense::hover());
                            crate::software::spinner_at(ui, spin, Some(t.accent_text));
                            ui.label(RichText::new(tl!("Generating summary…")).font(regular(TEXT_SIZE)).color(t.text_dim));
                        });
                    }
                }
            });
    });
    app.hit.add("summaryHoverPopover", candidate.key.message, area.response.rect);
    area.response.rect
}

#[cfg(test)]
pub(crate) fn current_state(ctx: &Context) -> Option<HoverState> {
    ctx.data(|d| d.get_temp::<HoverState>(state_slot()))
}
