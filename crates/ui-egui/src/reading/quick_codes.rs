// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Short codes in the visible message. Only the explicit Copy action hands
//! a value to the host. No code is part of an egui ID or the saved mailbox.

const LIMIT: usize = 64 * 1024;
const ROWS: usize = 3;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Kind {
    Verification,
    Product,
}

fn cue(prior: &str, word: &str) -> Option<Kind> {
    match word {
        "otp" | "passcode" | "2fa" | "mfa" => Some(Kind::Verification),
        "key" if matches!(prior, "product" | "serial" | "activation" | "license" | "licence" | "registration" | "software") => Some(Kind::Product),
        "code" if matches!(prior, "activation" | "registration" | "license" | "licence" | "redemption") => Some(Kind::Product),
        "code" | "pin" | "password"
            if matches!(
                prior,
                "one-time"
                    | "onetime"
                    | "single-use"
                    | "two-factor"
                    | "two-step"
                    | "guard"
                    | "temporary"
                    | "security"
                    | "sign-in"
                    | "login"
                    | "log-in"
                    | "verification"
                    | "authentication"
                    | "authorization"
                    | "confirmation"
                    | "access"
                    | "signin"
                    | "2-step"
                    | "mfa"
                    | "2fa"
            ) =>
        {
            Some(Kind::Verification)
        }
        "code" if matches!(prior, "your" | "the" | "in" | "this" | "enter" | "use" | "time" | "is") => Some(Kind::Verification),
        _ => None,
    }
}

fn digits(s: &str) -> bool {
    !s.is_empty() && s.bytes().all(|b| b.is_ascii_digit())
}

fn grouped_number(word: &str, next: &str) -> Option<String> {
    if let Some(num) = word.strip_prefix("G-")
        && num.len() == 6
        && digits(num)
    {
        return Some(num.to_owned());
    }
    if word.len() == 3 && next.len() == 3 && digits(word) && digits(next) {
        return Some(format!("{word}{next}"));
    }
    if let Some((left, right)) = word.split_once('-')
        && left.len() == 3
        && right.len() == 3
        && digits(left)
        && digits(right)
    {
        return Some(format!("{left}{right}"));
    }
    None
}

// A clipboard item can only be a short plain token. Don't trim out interior
// punctuation, bidi controls, decimal points, URL pieces, or shell syntax.
fn candidate(kind: Kind, word: &str, next: &str) -> Option<String> {
    if kind == Kind::Verification
        && let Some(joined) = grouped_number(word, next)
    {
        return Some(joined);
    }
    if !(4..=48).contains(&word.len()) || !word.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-') {
        return None;
    }
    if digits(word) {
        if (word.len() == 4 && matches!(word.get(..2), Some("19" | "20")))
            || (word.len() == 8
                && matches!(word.get(..2), Some("19" | "20"))
                && word.get(4..6).is_some_and(|s| ("01"..="12").contains(&s))
                && word.get(6..8).is_some_and(|s| ("01"..="31").contains(&s)))
        {
            return None;
        }
        return (word.len() <= 8 && !digits(next)).then(|| word.to_owned());
    }
    if kind == Kind::Product
        && word.split('-').count() >= 3
        && word.split('-').all(|part| (3..=6).contains(&part.len()) && part.bytes().all(|b| b.is_ascii_uppercase()))
    {
        return Some(word.to_owned());
    }
    let groups = word.split('-');
    if !word.bytes().any(|b| b.is_ascii_alphabetic()) || !word.bytes().any(|b| b.is_ascii_digit()) || groups.clone().any(|part| part.len() < 2) {
        return None;
    }
    match kind {
        Kind::Verification if word.len() <= 10 && groups.count() <= 2 => Some(word.to_owned()),
        Kind::Product if word.len() >= 8 => Some(word.to_owned()),
        _ => None,
    }
}

fn history(line: &str) -> bool {
    line.starts_with('>')
        || line.starts_with("from:")
        || line.starts_with("begin forwarded message:")
        || (line.starts_with("on ") && line.ends_with("wrote:"))
        || line.trim_start_matches(['-', ' ']).starts_with("original message")
        || line.trim_start_matches(['-', ' ']).starts_with("forwarded message")
}

fn clean(word: &str) -> &str {
    word.trim_matches(['.', ',', ';', '!', '?', '(', ')', '[', ']', '"', '“', '”'])
}

// Never offer a partial value when the scan stops inside a token.
fn bounded(text: &str, limit: usize) -> &str {
    if text.len() <= limit {
        return text;
    }
    let head = text.get(..text.floor_char_boundary(limit)).unwrap_or("");
    head.rsplit_once(char::is_whitespace).map_or("", |(before, _)| before)
}

fn scan(subject: &str, body: &str, include_history: bool) -> Vec<(Kind, String)> {
    let mut found = Vec::new();
    let mut pending = None;
    let subject = bounded(subject, 1024);
    let body = bounded(body, LIMIT);
    let is_reply = subject.trim_start().get(..3).is_some_and(|s| s.eq_ignore_ascii_case("re:") || s.eq_ignore_ascii_case("fw:"))
        || subject.trim_start().get(..4).is_some_and(|s| s.eq_ignore_ascii_case("fwd:"));
    let subject = if is_reply && !include_history { "" } else { subject };
    for line in std::iter::once(subject).chain(body.lines()).map(str::trim).filter(|s| !s.is_empty()).take(if include_history { LIMIT } else { 512 })
    {
        let lower = line.to_ascii_lowercase();
        if !include_history && history(&lower) {
            break;
        }
        let mut words = line.split(|c: char| c.is_whitespace() || c == ':').map(clean).filter(|s| !s.is_empty()).peekable();
        let mut prior = String::new();
        let mut previous = None;
        let mut n = 0;
        while let Some(word) = words.next() {
            let lo = word.to_ascii_lowercase();
            let next = words.peek().copied().unwrap_or("");
            if let Some(kind) = cue(&prior, &lo).or_else(|| (n == 0 && lo == "code" && lower.starts_with("code:")).then_some(Kind::Verification)) {
                pending = Some(kind);
                if let Some(value) = previous.take() {
                    if !found.iter().any(|(_, item)| *item == value) {
                        found.push((kind, value));
                    }
                    pending = None;
                }
            } else if let Some(kind) = pending {
                let phone = digits(word) && digits(next) && words.clone().nth(1).is_some_and(digits);
                if !phone && let Some(value) = candidate(kind, word, next) {
                    if !found.iter().any(|(_, item)| *item == value) {
                        found.push((kind, value));
                    }
                    pending = None;
                } else if !matches!(lo.as_str(), "is" | "your" | "the" | "code" | "below" | "pin" | "number" | "key" | "-" | "–" | "—" | "=") {
                    pending = None;
                }
            }
            if found.len() >= ROWS {
                return found;
            }
            if n == 0 || prior == "use" {
                previous = candidate(Kind::Verification, word, next).filter(|_| matches!(next.to_ascii_lowercase().as_str(), "is" | "to"));
            }
            if n >= 6 {
                previous = None;
            }
            if matches!(lo.as_str(), "verify" | "authenticate")
                && let Some(value) = previous.take()
                && !found.iter().any(|(_, item)| *item == value)
            {
                found.push((Kind::Verification, value));
            }
            prior = lo;
            n += 1;
        }
        if found.len() >= ROWS {
            break;
        }
    }
    found
}

/// A conservative local check before sharing a bounded excerpt with a provider.
/// The guard includes quoted text and credential markers the copy UI never offers.
pub fn contains_code(text: &str) -> bool {
    contains_message_code("", text)
}

pub fn contains_message_code(subject: &str, body: &str) -> bool {
    if subject.len() > 1024 || body.len() > LIMIT {
        return true;
    }
    [subject, body].into_iter().any(|s| {
        let lower = s.to_ascii_lowercase();
        [
            "verification code",
            "security code",
            "login code",
            "sign-in code",
            "one-time password",
            "one-time code",
            "single-use code",
            "activation code",
            "authentication code",
            "sign in code",
            "passcode",
            "product key",
            "activation key",
            "license key",
            "licence key",
            "api key",
            "api_key",
            "access token",
            "private key",
            "recovery code",
            "password reset",
            "backup code",
            "bearer ",
        ]
        .iter()
        .any(|cue| lower.contains(cue))
            || lower.split(|ch: char| !ch.is_ascii_alphanumeric()).any(|w| matches!(w, "otp" | "2fa" | "mfa"))
    }) || !scan(subject, body, true).is_empty()
}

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
