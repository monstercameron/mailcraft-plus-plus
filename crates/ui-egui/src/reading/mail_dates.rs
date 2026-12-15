// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! A date opens the existing appointment editor. Only its Save command can
//! create an event. Do not transfer message content to a calendar by default.
mod detect;
#[cfg(test)]
mod tests;

use super::Place;
use crate::{MailApp, dates, theme, widgets};
use mailcraft_model::Message;
use mailcraft_time::Zone;
use serde_json::json;
use std::sync::{Arc, Weak};

#[derive(Clone)]
struct Scan {
    message: Weak<Message>,
    zone: Zone,
    minute: i64,
    items: Arc<Vec<detect::Found>>,
}

fn key() -> egui::Id {
    egui::Id::unique("reading-mail-dates")
}
pub(super) fn forget(ctx: &egui::Context) {
    ctx.data_mut(|data| data.remove::<Scan>(key()));
}

fn candidates(app: &mut MailApp, ctx: &egui::Context, m: &Arc<Message>) -> Arc<Vec<detect::Found>> {
    let zone = app.session.zone();
    let now = app.session.now();
    let minute = now.div_euclid(60);
    let message = Arc::downgrade(m);
    if let Some(old) = ctx.data(|d| d.get_temp::<Scan>(key()))
        && old.message.ptr_eq(&message)
        && old.zone == zone
        && old.minute == minute
    {
        return old.items;
    }
    let sent = if m.date > 0 { m.date } else { m.received };
    let shown = m.shown_within(&mut mailcraft_model::shown::ShownBudget::of(512 * 1024));
    let text = shown.as_ref().map_or("", |v| v.text.as_ref());
    let clean = |s: &str, n| mailcraft_engine::cmd::item_from_message::clean_text(s, n);
    let mut matches = detect::scan(&clean(&m.subject, 512), &clean(text, 16384), sent, now, zone);
    // A preview must not expose a nearby sign-in code behind the masked Copy action.
    matches.retain(|f| !super::contains_code(&f.source));
    // Record newly detected days on a scan, not on each repaint. This neither
    // opens the appointment editor nor creates entries in the calendar.
    let today = app.session.today();
    if app.session.mailbox.remember_mail_days(m.id, today, matches.iter().map(|item| item.start.date)) {
        app.session.mailbox_changed();
        ctx.request_repaint();
    }
    let items = Arc::new(matches);
    let saved = Scan { message, zone, minute, items: items.clone() };
    ctx.data_mut(|d| d.insert_temp(key(), saved));
    items
}

fn conflicts(s: &mailcraft_engine::Session, item: &detect::Found) -> bool {
    // Match forms::event::new_span. A date alone covers the full local day.
    let start = item.start;
    let end = if item.all_day { mailcraft_time::DateTime::at_midnight(start.date.add_days(1)) } else { start.add_minutes(30) };
    mailcraft_engine::cmd::calendar::occurrences(s, start.date, end.date).iter().any(|slot| {
        slot.start < end
            && slot.end > start
            && slot.end > slot.start
            && s.mailbox.event(slot.event).is_some_and(|e| !e.cancelled && e.show_as != mailcraft_model::ShowAs::Free)
    })
}

#[derive(Clone)]
struct Busy {
    opening: u64,
    revision: u64,
    items: Weak<Vec<detect::Found>>,
    conflicts: Arc<Vec<bool>>,
}

fn busy_items(ctx: &egui::Context, s: &mailcraft_engine::Session, items: &Arc<Vec<detect::Found>>) -> Arc<Vec<bool>> {
    let id = key().with("busy");
    let weak = Arc::downgrade(items);
    if let Some(saved) = ctx.data(|d| d.get_temp::<Busy>(id))
        && saved.opening == s.openings()
        && saved.revision == s.rev()
        && saved.items.ptr_eq(&weak)
    {
        return saved.conflicts;
    }
    let conflicts = Arc::new(items.iter().map(|item| conflicts(s, item)).collect::<Vec<_>>());
    let saved = Busy { opening: s.openings(), revision: s.rev(), items: weak, conflicts: conflicts.clone() };
    ctx.data_mut(|d| d.insert_temp(id, saved));
    conflicts
}

fn open(app: &mut MailApp, m: &Message, item: &detect::Found) {
    let here = app.session.zone();
    if (!item.all_day && here.instant(item.start) <= app.session.now()) || (item.all_day && item.start.date <= app.session.today()) {
        app.status(tl!("That date has passed."));
        return;
    }
    // Use the same sanitized appointment title as a drop on Calendar.
    let fields = match app.session.run("mail.itemFromMessage", &json!({"id":m.id,"as":"appointment"})) {
        Ok(fields) => fields,
        Err(e) => {
            app.status(e.to_string());
            return;
        }
    };
    let start = if item.all_day { item.start.date.iso() } else { item.start.iso() };
    let fields = json!({"new":"appointment","title":fields.get("title").and_then(serde_json::Value::as_str).unwrap_or_default(),"start":start,"allDay":item.all_day});
    let _ = app.run("ui.openWindow", fields);
}

pub(super) fn show(app: &mut MailApp, ui: &mut egui::Ui, m: &Arc<Message>, place: Place, width: f32) {
    // Structured invitations already have their own response bar.
    if app.session.mailbox.in_junk(m.folder) || m.attachments.iter().any(|a| a.is_calendar()) {
        return;
    }
    let items = candidates(app, ui.ctx(), m);
    if items.is_empty() {
        return;
    }
    let busy = busy_items(ui.ctx(), &app.session, &items);
    let conflict = |i: usize| busy.get(i).copied().unwrap_or(false);
    let t = theme::Tokens::get(ui.ctx());
    let zone = app.session.zone().label();
    let twelve = app.session.prefs.twelve_hour;
    let label = |item: &detect::Found| {
        let day = dates::weekday_medium(item.start.date);
        if item.all_day { format!("{day} · {}", tl!("All day")) } else { format!("{day} · {} · {zone}", dates::clock(item.start, twelve)) }
    };
    let id = ui.make_persistent_id(("mail-date-choice", place, m.id, app.session.openings()));
    let mut choice = ui.data(|d| d.get_temp::<usize>(id)).filter(|&n| n < items.len()).unwrap_or_default();
    let Some(item) = items.get(choice) else { return };
    ui.scope(|ui| {
        ui.set_width(width);
        ui.spacing_mut().item_spacing = egui::vec2(7., 3.);
        ui.horizontal_wrapped(|ui| {
            if items.len() > 1 {
                egui::ComboBox::from_id_salt(id).selected_text(label(item)).width((width - 150.).clamp(100., 320.)).truncate().show_ui(ui, |ui| {
                    for (n, candidate) in items.iter().enumerate() {
                        let mut title = label(candidate);
                        if conflict(n) {
                            title.push_str(" - ");
                            title.push_str(tl!("Possible conflict"));
                        }
                        ui.selectable_value(&mut choice, n, title).on_hover_text(&candidate.source);
                    }
                });
                ui.data_mut(|d| d.insert_temp(id, choice));
            } else {
                ui.label(egui::RichText::new(label(item)).font(theme::semibold(12.)).color(t.text));
            }
            if conflict(choice) {
                ui.label(egui::RichText::new(tl!("Possible conflict")).font(theme::semibold(12.)).color(t.orange))
                    .on_hover_text(tl!("An event on a visible calendar overlaps this appointment."));
            }
            if widgets::icon_text_button(ui, "calendar", tl!("Add to calendar"), true)
                .on_hover_text(tl!("Review the date and time before saving an appointment."))
                .clicked()
                && let Some(selected) = items.get(choice)
            {
                open(app, m, selected);
            }
        });
        if let Some(selected) = items.get(choice) {
            ui.add(egui::Label::new(egui::RichText::new(&selected.source).font(theme::regular(12.)).color(t.text_dim)).truncate())
                .on_hover_text(&selected.source);
        }
        ui.add_space(10.);
    });
}
