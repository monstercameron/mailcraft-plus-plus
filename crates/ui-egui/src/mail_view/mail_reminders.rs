// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Reminder actions have their own hit area outside the message. Dismissing
//! one must never select, open, mark, or move the underlying message.
use super::*;
use mailcraft_time::Date;

type LastCheck = (u64, u64, Date, crate::ScanExclusions);

pub(super) fn refresh(app: &mut MailApp, ctx: &egui::Context) {
    if app.session.mailbox.mail_date_reminders.is_empty() {
        return;
    }
    ctx.request_repaint_after(std::time::Duration::from_secs(60));
    let today = app.session.today();
    let key = egui::Id::unique("mail-reminder-cleanup");
    let state = (app.session.openings(), app.session.rev(), today, app.ui.never_scan.clone());
    if ctx.data(|d| d.get_temp::<LastCheck>(key)).as_ref() == Some(&state) {
        return;
    }
    ctx.data_mut(|d| d.insert_temp(key, state));
    let mb = &mut app.session.mailbox;
    let mut records = std::mem::take(&mut mb.mail_date_reminders);
    let before = records.len();
    // A paged-out message is not a deleted message. Recheck its exclusions
    // when it is fetched again, before drawing the first row.
    records.retain(|r| Date::parse_iso(&r.day).is_some_and(|date| date >= today) && mb.message(r.message).is_none_or(|m| !app.ui.scan_excluded(m)));
    mb.mail_date_reminders = records;
    if mb.mail_date_reminders.len() != before {
        app.session.mailbox_changed();
    }
}

pub(super) fn label(app: &mut MailApp, ui: &mut Ui, id: Id, day: Date, rect: Rect, t: &Tokens) {
    let text = if day == app.session.today() { tl!("Reminder \u{b7} Today") } else { tl!("Reminder \u{b7} Tomorrow") };
    let tip = tl!("Dismiss this reminder and restore the usual order");
    let resp = ui
        .interact(rect, ui.scope_id().with(("dismissReminder", id, day)), Sense::click())
        .on_hover_cursor(egui::CursorIcon::PointingHand)
        .on_hover_text(tip);
    resp.widget_info(|| egui::WidgetInfo::labeled(egui::Role::Button, true, tip));
    app.hit.add("dismissReminder", id, rect);
    let compact = rect.width() < 220.;
    let action = if compact { tl!("\u{d7}") } else { tl!("Dismiss \u{d7}") };
    ui.painter().rect_filled(rect.shrink(1.), 4., if resp.hovered() { t.hover } else { t.accent_soft });
    paint_clipped(
        ui.painter(),
        pos2(rect.left() + 8., rect.center().y),
        (rect.width() - if compact { 34. } else { 90. }).max(0.),
        text,
        semibold(12.),
        t.accent_soft_text,
    );
    ui.painter().text(pos2(rect.right() - 9., rect.center().y), Align2::RIGHT_CENTER, action, regular(12.), t.accent_soft_text);
    if resp.clicked() && app.session.mailbox.dismiss_mail_day(id, day) {
        app.session.mailbox_changed();
        ui.ctx().request_repaint();
    }
}
