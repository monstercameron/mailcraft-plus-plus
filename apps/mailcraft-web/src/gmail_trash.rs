// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! The web Delete command moves linked mail to Deleted Items, then Gmail
//! Trash. An automated filing move never invokes this command.
#![cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]

use mailcraft_engine::Session;
use mailcraft_model::{AccountKind, FolderKind, Id, Mailbox, Message, Pending};
use serde::Deserialize;
use serde_json::{Value, json};

pub const ENDPOINT: &str = "/store/gmail-trash";
const MAX_REPLY_BYTES: usize = 16 << 10;

/// Validated single Gmail Inbox message targeted for an explicit Trash move.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Target {
    pub opening: u64,
    pub account: Id,
    pub message: Id,
    pub email: String,
    pub uid_validity: u32,
    pub uid: u32,
    pub message_id: String,
    pub subject: String,
    pub sender: String,
    pub source: Id,
    pub in_deleted: bool,
}

#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "PascalCase")]
pub struct TrashReply {
    pub validity: u32,
    #[serde(rename = "UID")]
    pub uid: u32,
    #[serde(default)]
    pub revision: String,
    #[serde(default)]
    pub total: usize,
    #[serde(default)]
    pub refreshed: bool,
}

fn gmail_inbox_uid(mb: &Mailbox, m: &Message, inbox_id: Id) -> Option<u32> {
    if m.folder == inbox_id {
        (m.uid != 0).then_some(m.uid)
    } else if m.uid == 0 {
        mb.pending.iter().find_map(|op| match op {
            Pending::Move { account, message, from, uid, to, .. }
                if *account == m.account && *message == m.id && *to == m.folder && *uid > 0 && from.eq_ignore_ascii_case("INBOX") =>
            {
                Some(*uid)
            }
            _ => None,
        })
    } else {
        None
    }
}

fn display_sender(m: &Message) -> String {
    let name = m.from.name.trim();
    let email = m.from.email.trim();
    let raw = match (name.is_empty(), email.is_empty()) {
        (false, false) => format!("{name} <{email}>"),
        (false, true) => name.to_owned(),
        (true, false) => email.to_owned(),
        (true, true) => "(unknown sender)".to_owned(),
    };
    raw.chars().take(160).collect()
}

fn display_subject(m: &Message) -> String {
    let subject = m.subject.trim();
    if subject.is_empty() { "(no subject)".to_owned() } else { subject.chars().take(160).collect() }
}

pub(super) fn resolve_message(session: &Session, id: Id) -> Result<Target, &'static str> {
    let mb = &session.mailbox;
    let m = mb.message(id).ok_or("Selected message is no longer available.")?;
    if m.draft {
        return Err("Drafts cannot be moved to Gmail Trash from here.");
    }
    let account = mb.account(m.account).ok_or("Gmail account is unavailable.")?;
    if account.is_shared()
        || account.kind != AccountKind::Imap
        || !account.incoming.as_ref().is_some_and(|s| s.host.eq_ignore_ascii_case("imap.gmail.com"))
    {
        return Err("Only Gmail IMAP messages can be moved to Gmail Trash.");
    }
    if account.email.is_empty() || account.email.len() > 320 || account.email.contains(['\0', '\r', '\n']) {
        return Err("Gmail account address is invalid.");
    }
    let inbox = mb.folder_of_kind(m.account, FolderKind::Inbox).and_then(|fid| mb.folder(fid)).ok_or("Gmail Inbox is unavailable.")?;
    if inbox.uid_validity == 0 || !inbox.remote.eq_ignore_ascii_case("INBOX") {
        return Err("Sync Gmail Inbox before moving messages to Gmail Trash.");
    }
    let uid = gmail_inbox_uid(mb, m, inbox.id).ok_or("This message is not linked to a live Gmail Inbox UID.")?;
    let in_deleted = mb.folder_of_kind(m.account, FolderKind::Deleted).is_some_and(|del| m.folder == del);
    Ok(Target {
        opening: session.openings(),
        account: m.account,
        message: m.id,
        email: account.email.clone(),
        uid_validity: inbox.uid_validity,
        uid,
        message_id: m.message_id.clone(),
        subject: display_subject(m),
        sender: display_sender(m),
        source: m.folder,
        in_deleted,
    })
}

/// Re-check that the mailbox opening, account, Inbox epoch, message identity and UID still match.
pub fn target_still_matches(session: &Session, target: &Target) -> bool {
    if session.openings() != target.opening {
        return false;
    }
    let mb = &session.mailbox;
    let Some(m) = mb.message(target.message) else {
        return false;
    };
    if m.draft || m.account != target.account || m.message_id != target.message_id {
        return false;
    }
    let Some(account) = mb.account(target.account) else {
        return false;
    };
    if account.is_shared()
        || account.kind != AccountKind::Imap
        || !account.incoming.as_ref().is_some_and(|s| s.host.eq_ignore_ascii_case("imap.gmail.com"))
        || account.email != target.email
    {
        return false;
    }
    let Some(inbox) = mb.folder_of_kind(target.account, FolderKind::Inbox).and_then(|fid| mb.folder(fid)) else {
        return false;
    };
    if inbox.uid_validity == 0 || inbox.uid_validity != target.uid_validity || !inbox.remote.eq_ignore_ascii_case("INBOX") {
        return false;
    }
    gmail_inbox_uid(mb, m, inbox.id) == Some(target.uid)
}

/// Resolve explicit IDs, including an unselected row's own Delete icon.
/// Never infer a remote delete from a move or from the currently focused row.
pub fn plan(session: &Session, ids: &[Id]) -> Result<Vec<Target>, &'static str> {
    let mb = &session.mailbox;
    let mut targets = Vec::new();
    let mut local = false;
    let mut seen = std::collections::HashSet::new();
    for &id in ids {
        let m = mb.message(id).ok_or("The message is no longer available.")?;
        let linked = mb
            .account(m.account)
            .is_some_and(|a| a.kind == AccountKind::Imap && a.incoming.as_ref().is_some_and(|s| s.host.eq_ignore_ascii_case("imap.gmail.com")))
            && !m.draft
            && (m.uid != 0 || mb.pending.iter().any(|p| matches!(p,Pending::Move{message,uid,..} if *message==id && *uid!=0)));
        if !linked {
            local = true;
            continue;
        }
        let target = resolve_message(session, id)?;
        if mb.folder_of_kind(m.account, FolderKind::Deleted).is_none() {
            return Err("Deleted Items is unavailable. No messages were deleted.");
        }
        if !seen.insert((target.account, target.uid_validity, target.uid)) {
            return Err("A message was listed twice. Refresh the Inbox first.");
        }
        targets.push(target);
    }
    if local && !targets.is_empty() {
        return Err("Select Gmail messages and local drafts separately.");
    }
    Ok(targets)
}

// Keep the original Inbox UID in Pending::Move until Gmail confirms. This
// allows the original folder to be restored on failure without losing flags.
pub fn stage(session: &mut Session, target: &Target) -> bool {
    if !target_still_matches(session, target) || !session.mailbox.message(target.message).is_some_and(|m| m.folder == target.source) {
        return false;
    }
    let Some(bin) = session.mailbox.folder_of_kind(target.account, FolderKind::Deleted) else { return false };
    if target.source != bin && session.mailbox.move_message(target.message, bin).is_err() {
        return false;
    }
    if !target_still_matches(session, target) {
        if target.source != bin {
            let _ = session.mailbox.move_message(target.message, target.source);
        }
        return false;
    }
    session.sel.messages.retain(|id| *id != target.message);
    session.mailbox_changed();
    true
}

pub fn restore(session: &mut Session, target: &Target) -> bool {
    let mb = &session.mailbox;
    if !target_still_matches(session, target)
        || target.in_deleted
        || mb.folder(target.source).is_none()
        || mb.folder_of_kind(target.account, FolderKind::Deleted) != mb.message(target.message).map(|m| m.folder)
    {
        return false;
    }
    if session.mailbox.move_message(target.message, target.source).is_err() {
        return false;
    }
    session.mailbox_changed();
    true
}

pub fn request_body(target: &Target) -> Value {
    json!({
        "Email": target.email,
        "Validity": target.uid_validity,
        "UID": target.uid,
    })
}

pub fn parse_reply(bytes: &[u8], target: &Target) -> Result<TrashReply, &'static str> {
    if bytes.is_empty() || bytes.len() > MAX_REPLY_BYTES {
        return Err("Unexpected response from Gmail Trash. Sync Inbox to verify.");
    }
    let reply: TrashReply = serde_json::from_slice(bytes).map_err(|_| "Unexpected response from Gmail Trash. Sync Inbox to verify.")?;
    if reply.validity != target.uid_validity || reply.uid != target.uid {
        return Err("Relay response did not match the selected message. Sync Inbox to verify.");
    }
    if reply.total > 100_000 || (reply.refreshed && reply.revision.is_empty()) {
        return Err("Unexpected response from Gmail Trash. Sync Inbox to verify.");
    }
    Ok(reply)
}

pub fn error_for_status(status: u16) -> &'static str {
    match status {
        400 => "Invalid Gmail Trash request. Nothing was changed.",
        401 | 403 => "Session expired. Reopen Personal Mail before moving messages to Gmail Trash.",
        404 => "This message is no longer in Gmail Inbox. Sync Inbox to refresh.",
        405 => "This relay does not support Gmail Trash requests. Update the relay.",
        409 => "Gmail sync is paused or Inbox changed. Use Sync Inbox to reconnect, then try again.",
        429 => "Relay is busy. Try again in a moment.",
        502 => "Gmail did not confirm the move to Trash. Sync Inbox to verify.",
        503 => "Gmail Trash is temporarily unavailable. Check the relay and Gmail connection.",
        _ => "Could not confirm the move to Gmail Trash. Sync Inbox to verify.",
    }
}

/// Apply local state after the relay confirms `UID MOVE` to Gmail Trash succeeded.
///
/// Only detach the confirmed Inbox UID. The user may have moved the
/// staged message elsewhere while the relay was working.
pub fn apply_success(session: &mut Session, target: &Target) -> bool {
    if !target_still_matches(session, target) {
        return false;
    }
    if let Ok(m) = session.mailbox.message_mut(target.message) {
        m.uid = 0;
        m.synced = None;
    }
    session.mailbox.pending.retain(|op| match op {
        Pending::Move { account, message, from, uid, .. } => {
            !(*account == target.account && (*message == target.message || (from.eq_ignore_ascii_case("INBOX") && *uid == target.uid)))
        }
        Pending::Delete { account, from, uid, .. } => !(*account == target.account && from.eq_ignore_ascii_case("INBOX") && *uid == target.uid),
    });
    #[cfg(target_arch = "wasm32")]
    if let Some(q) = session.mailbox.neural_queue.as_mut()
        && q.account == target.account
        && q.epoch == target.uid_validity
    {
        q.finish(target.uid);
    }
    session.mailbox_changed();
    true
}

#[cfg(target_arch = "wasm32")]
mod web_ui {
    use super::*;
    use mailcraft_ui_egui::{MailApp, widgets};
    use std::sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
        mpsc,
    };
    use wasm_bindgen::JsCast;
    use wasm_bindgen_futures::{JsFuture, spawn_local};
    use web_sys::{Headers, RequestCache, RequestInit, RequestMode, RequestRedirect, Response};

    // The relay allows 45s for IMAP and up to 30s for the subsequent refresh.
    const REQUEST_TIMEOUT_MS: u32 = 85_000;
    const UNREACHABLE: &str = "The relay did not confirm the move. Sync Inbox to check Gmail.";

    #[derive(Clone, Default)]
    struct Request {
        targets: Vec<Target>,
        confirm: bool,
    }

    pub fn install(services: &mut mailcraft_ui_egui::Services, ctx: &egui::Context) {
        let wake = ctx.clone();
        services.delete_linked = Some(Box::new(move |session, ids, by_hand| {
            let targets = plan(session, ids).map_err(str::to_owned)?;
            if targets.is_empty() {
                return Ok(false);
            }
            let confirm = targets.len() > 1 || !by_hand;
            wake.data_mut(|d| d.insert_temp(egui::Id::unique("gmail-trash-request"), Request { targets, confirm }));
            wake.request_repaint();
            Ok(true)
        }));
    }

    struct Job {
        target: Target,
        response: mpsc::Receiver<Result<TrashReply, &'static str>>,
        stop: Arc<AtomicBool>,
    }
    impl Drop for Job {
        fn drop(&mut self) {
            self.stop.store(true, Ordering::Relaxed);
        }
    }

    #[derive(Default)]
    pub struct GmailTrash {
        confirm: Vec<Target>,
        queue: std::collections::VecDeque<Target>,
        jobs: Vec<Job>,
        error: Option<String>,
        refresh_needed: bool,
    }
    impl GmailTrash {
        // The main shortcut router otherwise consumes Escape before web overlays render.
        pub fn handle_escape(&mut self, ctx: &egui::Context) {
            if (self.error.is_some() || !self.confirm.is_empty()) && ctx.input_mut(|i| i.consume_key(egui::Modifiers::NONE, egui::Key::Escape)) {
                if self.error.take().is_none() {
                    self.confirm.clear();
                }
                ctx.request_repaint();
            }
        }
        pub fn take_refresh(&mut self) -> bool {
            std::mem::take(&mut self.refresh_needed)
        }
        pub fn activity(&self, rows: &mut mailcraft_ui_egui::message_activity::MessageActivity) {
            for job in &self.jobs {
                rows.report(job.target.message, "Moving to Gmail Trash");
            }
        }
        fn dispatch(&mut self, app: &mut MailApp, ctx: &egui::Context) {
            while self.jobs.len() < 3
                && let Some(target) = self.queue.pop_front()
            {
                if !crate::web::writer() || app.offline() {
                    self.queue.clear();
                    self.error = Some("Delete stopped. Switch to the active tab and work online to delete mail.".into());
                    return;
                }
                if self.jobs.iter().any(|job| job.target.message == target.message) {
                    continue;
                }
                if !stage(&mut app.session, &target) {
                    self.error = Some("This message changed or could not move to Deleted Items. Sync Inbox and try again.".into());
                    continue;
                }
                let (tx, response) = mpsc::channel();
                let stop = Arc::new(AtomicBool::new(false));
                self.jobs.push(Job { target: target.clone(), response, stop: stop.clone() });
                let wake = ctx.clone();
                spawn_local(async move {
                    let result = send_trash(&target, stop).await;
                    let _ = tx.send(result);
                    wake.request_repaint();
                });
                app.status("Moved to Deleted Items. Updating Gmail Trash…");
                ctx.request_repaint();
            }
        }
        pub fn ui(&mut self, app: &mut MailApp, ctx: &egui::Context, demo: bool) {
            let request = ctx.data_mut(|d| d.remove_temp::<Request>(egui::Id::unique("gmail-trash-request")));
            if demo {
                *self = Self::default();
                return;
            }
            if let Some(request) = request {
                if !self.confirm.is_empty() {
                    app.status("Finish the current delete first.");
                } else if !crate::web::writer() || app.offline() {
                    self.error = Some("Work online in the active tab to delete from MailCraft and Gmail.".into());
                } else if request.confirm {
                    self.confirm = request.targets;
                } else {
                    self.queue.extend(request.targets);
                }
            }
            let mut i = 0;
            while i < self.jobs.len() {
                let reply = match self.jobs[i].response.try_recv() {
                    Ok(answer) => answer,
                    Err(mpsc::TryRecvError::Empty) => {
                        i += 1;
                        continue;
                    }
                    Err(mpsc::TryRecvError::Disconnected) => Err("Gmail did not confirm the move. Sync Inbox to verify."),
                };
                let job = self.jobs.swap_remove(i);
                if job.target.opening != app.session.openings() {
                    continue;
                }
                self.refresh_needed = true;
                match reply {
                    Ok(_) => {
                        if apply_success(&mut app.session, &job.target) {
                            app.status("Deleted in MailCraft and moved to Gmail Trash.");
                        } else {
                            app.status("Gmail moved the message to Trash. Sync Inbox to refresh the local copy.");
                        }
                    }
                    Err(why) => {
                        let restored = restore(&mut app.session, &job.target);
                        let status = if restored { "Returned to its previous folder." } else { "Check the message in Deleted Items." };
                        self.error = Some(format!("{}\n{status} {why}", job.target.subject));
                        if !self.queue.is_empty() {
                            self.queue.clear();
                            app.status("Remaining deletes cancelled.");
                        }
                    }
                }
                ctx.request_repaint();
            }
            if !self.confirm.is_empty() {
                let mut accept = false;
                let mut cancel = false;
                let count = self.confirm.len();
                let modal = egui::Modal::new(egui::Id::unique("gmail-trash-confirm")).show(ctx, |ui| {
                    ui.set_width(375.);
                    ui.heading("Delete mail");
                    ui.add_space(6.);
                    if let [one] = self.confirm.as_slice() {
                        ui.label(&one.sender);
                        ui.label(&one.subject);
                        ui.label("Move this message to Deleted Items and Gmail Trash?");
                    } else {
                        ui.label(format!("Move {count} messages to Deleted Items and Gmail Trash?"));
                    }
                    ui.horizontal(|ui| {
                        accept = widgets::primary_button(ui, "Delete", true).clicked();
                        cancel |= widgets::plain_button(ui, "Cancel").clicked();
                    });
                });
                if cancel || modal.should_close() {
                    self.confirm.clear();
                } else if accept {
                    self.queue.extend(self.confirm.drain(..));
                }
            }
            self.dispatch(app, ctx);
            if let Some(why) = &self.error {
                let mut open = true;
                let mut close = false;
                egui::Window::new("Delete interrupted")
                    .resizable(false)
                    .collapsible(false)
                    .open(&mut open)
                    .default_width(370.)
                    .anchor(egui::Align2::CENTER_CENTER, egui::Vec2::ZERO)
                    .show(ctx, |ui| {
                        ui.label(why);
                        close = widgets::plain_button(ui, "Close").clicked();
                    });
                if close || !open || ctx.input(|i| i.key_pressed(egui::Key::Escape)) {
                    self.error = None;
                }
            }
        }
    }

    async fn send_trash(target: &Target, cancel: Arc<AtomicBool>) -> Result<TrashReply, &'static str> {
        let window = web_sys::window().ok_or(UNREACHABLE)?;
        let watch = crate::fetch::Watch::start(&window, cancel, Some(REQUEST_TIMEOUT_MS)).map_err(|_| UNREACHABLE)?;
        let headers = Headers::new().map_err(|_| UNREACHABLE)?;
        headers.set("X-Personal-Mail", "1").map_err(|_| UNREACHABLE)?;
        headers.set("Content-Type", "application/json").map_err(|_| UNREACHABLE)?;
        let init = RequestInit::new();
        init.set_method("POST");
        init.set_cache(RequestCache::NoStore);
        init.set_mode(RequestMode::SameOrigin);
        init.set_redirect(RequestRedirect::Error);
        init.set_signal(Some(&watch.controller.signal()));
        init.set_headers(&headers);
        init.set_body(&request_body(target).to_string().into());
        let resp: Response =
            JsFuture::from(window.fetch_with_str_and_init(ENDPOINT, &init)).await.map_err(|_| UNREACHABLE)?.dyn_into().map_err(|_| UNREACHABLE)?;
        let status = resp.status();
        if status != 200 {
            return Err(error_for_status(status));
        }
        let bytes = crate::fetch::body(&resp, MAX_REPLY_BYTES).await.map_err(|_| "Unexpected response from Gmail Trash. Sync Inbox to verify.")?;
        parse_reply(&bytes, target)
    }
}

#[cfg(target_arch = "wasm32")]
pub use web_ui::{GmailTrash, install};
