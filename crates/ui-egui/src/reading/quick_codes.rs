// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
#[cfg(test)]
use mailcraft_model::quick_codes::LIMIT;
use mailcraft_model::quick_codes::{Kind, scan};
pub use mailcraft_model::quick_codes::{contains_code, contains_message_code};

use super::Place;
use crate::{
    MailApp,
    theme::{Tokens, regular, semibold},
    widgets,
};
use mailcraft_model::{Message, shown::ShownBudget};
use std::sync::{Arc, Weak};

fn from_message(m: &Message) -> Vec<(Kind, String)> {
    let body = m.shown_within(&mut ShownBudget::of(512 * 1024));
    scan(&m.subject, body.as_ref().map_or("", |b| b.text.as_ref()), false)
}

// Only the current preview is cached. It is temporary and cleared on lock.
#[derive(Clone)]
struct Preview {
    message: Weak<Message>,
    rows: Vec<(Kind, String)>,
}

fn cache_key() -> egui::Id {
    egui::Id::unique("quick-codes")
}

pub(super) fn forget(ctx: &egui::Context) {
    ctx.data_mut(|d| d.remove::<Preview>(cache_key()));
}

// Age is based on the message, never a claim about a code's validity.
fn verification_age(kind: Kind, received: i64, now: i64) -> Option<(String, u64)> {
    if kind != Kind::Verification || received <= 0 || received > now {
        return None;
    }
    let age = now.abs_diff(received);
    let (label, step) = match age {
        0..60 => (tl!("Just now").to_owned(), 60),
        60..3600 => (tln!(age / 60, "{n} minute ago", "{n} minutes ago"), 60),
        3600..86400 => (tln!(age / 3600, "{n} hour ago", "{n} hours ago"), 3600),
        _ => (tln!(age / 86400, "{n} day ago", "{n} days ago"), 86400),
    };
    Some((label, step - age % step))
}

pub(super) fn show(app: &mut MailApp, ui: &mut egui::Ui, m: &Arc<Message>, place: Place, width: f32) {
    if m.unfetched || app.session.mailbox.in_junk(m.folder) {
        return;
    }
    let key = cache_key();
    let preview = ui.data(|data| data.get_temp::<Preview>(key)).filter(|p| p.message.ptr_eq(&Arc::downgrade(m))).unwrap_or_else(|| {
        let next = Preview { message: Arc::downgrade(m), rows: from_message(m) };
        ui.data_mut(|d| d.insert_temp(key, next.clone()));
        next
    });
    if preview.rows.is_empty() {
        return;
    }
    let t = Tokens::get(ui.ctx());
    let now = crate::now_ms();
    egui::Frame::NONE.fill(t.accent_soft).corner_radius(5.).inner_margin(egui::Margin::symmetric(10, 6)).show(ui, |ui| {
        ui.set_width((width - 20.).max(24.));
        for (index, (kind, value)) in preview.rows.iter().enumerate() {
            let id = key.with((place, app.session.openings(), m.account, m.id, index));
            let copied = ui.data(|d| d.get_temp::<f64>(id)).is_some_and(|until| until > now);
            ui.horizontal_wrapped(|ui| {
                ui.spacing_mut().item_spacing.x = 8.;
                let label = match kind {
                    Kind::Verification => tl!("Verification code"),
                    Kind::Product => tl!("Product key"),
                };
                ui.label(egui::RichText::new(label).font(semibold(13.)).color(t.accent_soft_text));
                ui.label(egui::RichText::new(value.as_str()).font(regular(13.)).color(t.accent_soft_text));
                let (icon, text) = if copied { ("check", tl!("Copied")) } else { ("copy", tl!("Copy")) };
                if widgets::icon_text_button(ui, icon, text, true).on_hover_text(tl!("Copy the full value to the clipboard")).clicked() {
                    ui.ctx().copy_text(value.clone());
                    ui.data_mut(|d| d.insert_temp(id, now + 1600.));
                    ui.ctx().request_repaint();
                    ui.ctx().request_repaint_after(std::time::Duration::from_millis(1650));
                }
                if let Some((age, delay)) = verification_age(*kind, m.received, (now / 1000.) as i64) {
                    ui.label(egui::RichText::new(age).font(regular(12.)).color(t.accent_soft_text));
                    ui.ctx().request_repaint_after(std::time::Duration::from_secs(delay));
                }
            });
        }
    });
    ui.add_space(10.);
}

#[cfg(test)]
#[path = "quick_codes_tests.rs"]
mod tests;
