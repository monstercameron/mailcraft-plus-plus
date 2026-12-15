// SPDX-License-Identifier: MIT OR Apache-2.0
//! One explicit, bounded preview. Never retrieves other pages or attachments.
use crate::ai_privacy::{minimize, sender_domain, sender_role};
use mailcraft_engine::cmd::encrypting::{Will, will_encrypt};
use mailcraft_model::{FolderKind, Message};
use mailcraft_time::{DateTime, Weekday};
use mailcraft_ui_egui::{MailApp, reading::contains_code};

pub const MAX_SOURCES: usize = 12;
pub const MAX_TEXT: usize = 14000;
#[derive(Default, PartialEq, Eq, Clone, Debug)]
pub struct Review {
    pub text: String,
    pub refs: Vec<(u64, String)>,
    pub opening: u64,
    pub draft: Option<u64>,
}
const NO_MAIL: &str = "Select downloaded mail without protected content, excluded addresses or codes.";
fn permitted(app: &MailApp, m: &Message) -> bool {
    !app.ui.scan_excluded(m)
        && (!m.only_a_part_here() || (m.unfetched && (m.list_excerpt.is_some() || m.list_summary.is_some())))
        && !m.draft
        && !m.parts_sealed
        && !m.has_original()
        && !m.looks_protected()
        && !m.body_is_kept()
        && !m.kept.as_ref().is_some_and(|k| k.failed)
}
fn clean(s: &str, cap: usize) -> Option<String> {
    let part: String = s.chars().take(cap).collect();
    if contains_code(&part) {
        return None;
    }
    let text = minimize(&part).replace("[M", "(M").split_whitespace().collect::<Vec<_>>().join(" ");
    Some(text.chars().take(cap).collect())
}
fn source(app: &MailApp, m: &Message, cap: usize) -> Option<String> {
    if !permitted(app, m) {
        return None;
    }
    let body = if m.unfetched {
        if let Some(excerpt) = m.list_excerpt.as_deref().filter(|s| !s.trim().is_empty()) {
            format!("Saved excerpt only: {}", clean(excerpt, cap)?)
        } else {
            format!("Generated summary only, verify against original: {}", clean(m.list_summary.as_deref()?, cap)?)
        }
    } else {
        clean(&m.shown().text, cap)?
    };
    let subject = clean(&m.subject, 200)?;
    if body.is_empty() && subject.is_empty() {
        return None;
    }
    let author = if app.session.mailbox.account(m.account).is_some_and(|a| a.email.eq_ignore_ascii_case(&m.from.email)) {
        "me".to_owned()
    } else {
        format!("{} at {}", sender_role(&m.from.email), sender_domain(&m.from.email))
    };
    Some(format!("{} · {} · answered flag {}\n{}\n{}", app.session.local(m.date).iso(), author, m.answered, subject, body))
}
fn windows(app: &MailApp) -> Vec<String> {
    let s = &app.session;
    let now = s.local_now();
    let busy = mailcraft_engine::cmd::calendar::occurrences(s, now.date, now.date.add_days(7));
    let mut options = Vec::new();
    for d in 0..7 {
        let day = now.date.add_days(d);
        if matches!(day.weekday(), Weekday::Sat | Weekday::Sun) {
            continue;
        }
        for hour in [10, 14, 16, 9, 11, 13, 15] {
            let Some(start) = DateTime::new(day, hour, 0, 0) else { continue };
            let end = start.add_minutes(30);
            if start < now.add_minutes(60)
                || busy.iter().any(|b| {
                    b.start < end
                        && b.end > start
                        && b.end > b.start
                        && s.mailbox.event(b.event).is_some_and(|e| !e.cancelled && e.show_as != mailcraft_model::ShowAs::Free)
                })
            {
                continue;
            }
            options.push(format!("{} to {}", start.iso(), end.time_short(false)));
            break;
        }
        if options.len() == 3 {
            break;
        }
    }
    options
}
fn draft_input(app: &MailApp, id: u64) -> Result<(String, Option<u64>), &'static str> {
    let s = &app.session;
    let c = s.composing_by_id(id).ok_or("Open a draft to review it.")?;
    if s.signature_edit.is_some()
        || c.encrypt == Some(true)
        || c.draft_sealed.is_some()
        || c.names_left_out
        || !matches!(will_encrypt(s, c), Will::Clear)
        || [&c.from, &c.to, &c.cc, &c.bcc, &c.reply_to].iter().any(|v| app.ui.never_scan.matches_list(v))
        || c.source
            .into_iter()
            .chain(c.draft)
            .chain(c.also.iter().copied())
            .any(|id| s.mailbox.message(id).is_none_or(|m| app.ui.scan_excluded(m) || m.parts_sealed || m.looks_protected()))
    {
        return Err("This draft is protected or includes an excluded address.");
    }
    let text = c.body.plain();
    let end = crate::author_end::author_end(&text, c.body.text().signature_start());
    let own: String = text.chars().take(end).collect();
    if own.trim().is_empty() {
        return Err("Write a draft first. Quoted text and signatures are left out.");
    }
    if end > 6000 {
        return Err("Draft review supports up to 6,000 characters.");
    }
    let block = "Remove private codes and keys before reviewing this draft.";
    let attachments = c
        .attachments
        .iter()
        .filter(|a| !a.inline)
        .map(|a| match a.mime.as_str() {
            "application/pdf" => "PDF",
            "text/plain" => "text",
            "text/csv" => "CSV",
            t if t.starts_with("image/") => "image",
            t if t.contains("spreadsheet") => "spreadsheet",
            t if t.contains("wordprocessing") => "document",
            _ => "other",
        })
        .collect::<Vec<_>>();
    let recipient = if c.to.is_empty() {
        "unspecified"
    } else if s
        .mailbox
        .account(c.account)
        .and_then(|a| a.email.split_once('@'))
        .is_some_and(|(_, d)| !d.is_empty() && c.to.to_lowercase().contains(&format!("@{}", d.to_lowercase())))
    {
        "includes a same-domain address"
    } else {
        "external or unknown"
    };
    let body = format!(
        "Draft · recipient {} · cc present {} · bcc present {} · {} attachments ({})\n{}\n{}",
        recipient,
        !c.cc.is_empty(),
        !c.bcc.is_empty(),
        attachments.len(),
        attachments.iter().take(16).copied().collect::<Vec<_>>().join(", "),
        clean(&c.subject, 200).ok_or(block)?,
        clean(&own, 6000).ok_or(block)?
    );
    Ok((body, c.source))
}
pub fn collect(app: &mut MailApp, index: usize, draft: Option<u64>, question: &str) -> Result<Review, &'static str> {
    let s = &app.session;
    let mut review = Review { opening: s.openings(), text: format!("Local date {}\n", s.local_now().date.iso()), ..Default::default() };
    let mut ids = Vec::new();
    let selected = s.sel.messages.clone();
    if index == 4 {
        let q = clean(question, 500).ok_or("Leave verification codes and keys out of questions.")?;
        if q.is_empty() {
            return Err("Enter a question about these messages.");
        }
        review.text.push_str(&format!("My question: {q}\n"));
    }
    if index == 22 {
        let slots = windows(app);
        if slots.is_empty() {
            return Err("No free daytime slots found in the next seven days.");
        }
        review.text.push_str(&format!("Available windows in my local time, visible calendars only: {}\n", slots.join(", ")));
    }
    if (15..20).contains(&index) {
        let id = draft.or_else(|| s.compose_id()).ok_or("Open a draft, then right-click its body and choose Review draft with AI.")?;
        let (text, source) = draft_input(app, id)?;
        review.refs.push((0, "Draft".to_owned()));
        review.text.push_str(&format!("\n[M1] {text}\n"));
        review.draft = Some(id);
        if let Some(id) = source {
            ids.push(id)
        } else if index == 15 || index == 17 {
            return Err("Open a reply with a downloaded original for this check.");
        }
    } else if index < 5 {
        if selected.len() > 1 {
            ids.extend(selected.iter().rev().copied().take(MAX_SOURCES))
        } else {
            let mb = &s.mailbox;
            let account = s
                .reading_message()
                .map(|m| m.account)
                .or_else(|| mb.folder(s.view.folder).map(|f| f.account))
                .or_else(|| mb.accounts.first().map(|a| a.id))
                .ok_or(NO_MAIL)?;
            let inbox = mb.folder_of_kind(account, FolderKind::Inbox).ok_or(NO_MAIL)?;
            let mut candidates = mb
                .messages
                .values()
                .filter(|m| m.account == account && m.folder == inbox && permitted(app, m))
                .map(|m| (m.date, m.id))
                .collect::<Vec<_>>();
            candidates.sort_unstable_by(|a, b| b.cmp(a));
            ids.extend(candidates.into_iter().take(MAX_SOURCES).map(|(_, id)| id));
        }
    } else {
        let id = s.reading().ok_or(NO_MAIL)?;
        if !s.mailbox.message(id).is_some_and(|m| permitted(app, m)) {
            return Err(NO_MAIL);
        }
        ids.push(id);
        if !(10..15).contains(&index) {
            let thread = app.session.conversation(id);
            ids.extend(thread.iter().copied().filter(|other| *other != id).take(MAX_SOURCES - 1));
        }
    }
    let cap = if review.draft.is_some() { 4200 } else { (8600 / ids.len().max(1)).clamp(650, 6000) };
    for (pos, id) in ids.into_iter().enumerate() {
        let Some(m) = app.session.mailbox.message(id) else { continue };
        let Some(body) = source(app, m, cap) else {
            if (index >= 5 && pos == 0) || selected.len() > 1 {
                return Err(NO_MAIL);
            }
            continue;
        };
        let fragment = format!("\n[M{}] {body}\n", review.refs.len() + 1);
        if review.text.chars().count() + fragment.chars().count() > MAX_TEXT {
            break;
        }
        review.text.push_str(&fragment);
        review.refs.push((id, m.subject.chars().take(60).collect()));
    }
    if review.refs.is_empty() || contains_code(&review.text) {
        return Err(NO_MAIL);
    }
    if index == 7 && review.refs.len() < 2 {
        return Err("Compare changes needs two downloaded messages from this conversation.");
    }
    Ok(review)
}

// Replies are plain selectable text only. Reject fabricated source numbers.
pub fn valid_answer(text: &str, count: usize) -> bool {
    if text.trim().is_empty() || text.len() > 24000 || count == 0 || !crate::ai_privacy::safe_response(text) || contains_code(text) {
        return false;
    }
    let lower = text.to_ascii_lowercase();
    if ["http://", "https://", "javascript:", "<script", "]("].iter().any(|part| lower.contains(part)) {
        return false;
    }
    let mut cited = false;
    for rest in text.split("[M").skip(1) {
        let Some((num, _)) = rest.split_once(']') else { return false };
        if num.is_empty() || num.starts_with('0') || !num.bytes().all(|b| b.is_ascii_digit()) || num.parse::<usize>().map_or(true, |n| n > count) {
            return false;
        }
        cited = true;
    }
    cited
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn grounded_results() {
        assert!(valid_answer("One update [M1]. Next date [M2].", 2));
        for text in ["No references", "Bad [M3]", "[M1] [M0]", "[M1] [M01]", "Open https://example.org [M1]"] {
            assert!(!valid_answer(text, 2));
        }
    }
    fn sample() -> MailApp {
        let now = mailcraft_time::iso_to_timestamp("2026-10-14T16:00", 0).unwrap();
        let mut mb = mailcraft_engine::sample::mailbox(now, 0);
        let id = mb.messages.values().find(|m| !m.draft).unwrap().id;
        let m = mb.message_mut(id).unwrap();
        m.subject = "Project meeting".into();
        m.body.html = None;
        m.body.text = "Can you review the proposal from private@example.org?".into();
        let mut s = mailcraft_engine::Session::at(mb, now, 0);
        s.sel.messages = vec![id];
        MailApp::new(s, Default::default())
    }
    #[test]
    fn protections() {
        let mut app = sample();
        let id = app.session.sel.messages[0];
        let m = app.session.mailbox.message(id).unwrap();
        let mail = m.from.email.clone();
        assert!(!source(&app, m, 4000).unwrap().contains("private@example.org"));
        app.ui.never_scan.add(&mail).unwrap();
        assert!(source(&app, app.session.mailbox.message(id).unwrap(), 4000).is_none());
    }
    #[test]
    fn no_implicit_drafts_or_questions() {
        let mut app = sample();
        assert!(collect(&mut app, 15, None, "").is_err());
        assert!(collect(&mut app, 4, None, "  ").is_err());
        assert!(clean("Verification code 482910", 200).is_none());
    }
    #[test]
    fn weekday_slots_and_bounds() {
        let app = sample();
        let slots = windows(&app);
        assert!(!slots.is_empty() && slots.len() <= 3);
        assert!(slots.iter().all(|t| !t.contains("2026-10-17") && !t.contains("2026-10-18")));
        assert_eq!(clean(&"a ".repeat(9000), 600).unwrap().chars().count(), 599);
    }
}
