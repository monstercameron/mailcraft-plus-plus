// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Deliberate, user-confirmed Gmail Trash move for browser Gmail.
//!
//! Ordinary local-only `mail.delete` and Jev filing moves both emit `Pending::Move`
//! and cannot be safely distinguished after the fact, so Gmail Trash is a separate
//! explicit action that asks the user to confirm one specific message before
//! sending `POST /store/gmail-trash`. Never permanently deletes, expunges, or
//! modifies unrelated messages, flags, or Jev views.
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
    pub folder_name: String,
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

/// Resolve and validate a single explicitly selected Gmail message.
pub fn resolve_target(session: &Session, id: Id) -> Result<Target, &'static str> {
    if session.sel.messages.len() != 1 || session.sel.messages.first().copied() != Some(id) {
        return Err("Select one Gmail message before moving it to Gmail Trash.");
    }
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
        folder_name: mb.folder_path(m.folder),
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
        502 => "Gmail could not move this message to Trash with IMAP MOVE. Nothing was changed.",
        503 => "Gmail Trash is temporarily unavailable. Check the relay and Gmail connection.",
        _ => "Could not move this message to Gmail Trash. Nothing was changed.",
    }
}

/// Apply local state after the relay confirms `UID MOVE` to Gmail Trash succeeded.
///
/// Moves only the single confirmed message into local Deleted Items (never
/// permanently deletes it), unlinks its Gmail Inbox UID and any pending Inbox
/// move/delete op for that message, and leaves all unrelated messages, flags,
/// and Jev views untouched.
pub fn apply_success(session: &mut Session, target: &Target) -> bool {
    if !target_still_matches(session, target) {
        return false;
    }
    let deleted = session.mailbox.folder_of_kind(target.account, FolderKind::Deleted);
    if let Some(deleted_id) = deleted
        && session.mailbox.message(target.message).is_some_and(|m| m.folder != deleted_id)
    {
        let _ = session.mailbox.move_message(target.message, deleted_id);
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
    use mailcraft_ui_egui::{MailApp, theme::Tokens, widgets};
    use std::sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
        mpsc,
    };
    use wasm_bindgen::JsCast;
    use wasm_bindgen_futures::{JsFuture, spawn_local};
    use web_sys::{Headers, RequestCache, RequestInit, RequestMode, RequestRedirect, Response};

    const REQUEST_TIMEOUT_MS: u32 = 60_000;
    const UNREACHABLE: &str = "Could not reach the relay. Check your connection and try again.";

    #[derive(Default)]
    pub struct GmailTrash {
        target: Option<Target>,
        pending: Option<mpsc::Receiver<Result<TrashReply, &'static str>>>,
        cancel: Arc<AtomicBool>,
        error: Option<&'static str>,
        refresh_needed: bool,
    }

    impl GmailTrash {
        pub fn take_refresh(&mut self) -> bool {
            std::mem::take(&mut self.refresh_needed)
        }

        pub fn activity(&self, rows: &mut mailcraft_ui_egui::message_activity::MessageActivity) {
            if self.pending.is_some()
                && let Some(target) = &self.target
            {
                rows.report(target.message, "Moving to Gmail Trash");
            }
        }

        fn reset(&mut self) {
            self.cancel.store(true, Ordering::Relaxed);
            self.target = None;
            self.pending = None;
            self.error = None;
        }

        fn begin(&mut self, ctx: &egui::Context, target: Target) {
            let (tx, rx) = mpsc::channel();
            self.cancel = Arc::new(AtomicBool::new(false));
            self.pending = Some(rx);
            self.error = None;
            let stop = self.cancel.clone();
            let wake = ctx.clone();
            spawn_local(async move {
                let result = send_trash(&target, stop).await;
                let _ = tx.send(result);
                wake.request_repaint();
            });
        }

        pub fn ui(&mut self, app: &mut MailApp, ctx: &egui::Context, demo: bool) {
            if let Some(id) = ctx.data_mut(|d| d.remove_temp::<Id>(egui::Id::unique("gmail-trash-request")))
                && !demo
                && self.pending.is_none()
                && let Ok(target) = resolve_target(&app.session, id)
            {
                self.target = Some(target);
                self.error = None;
            }

            if demo {
                if self.target.is_some() || self.pending.is_some() {
                    self.reset();
                }
                return;
            }

            if let Some(answer) = self.pending.as_ref().map(mpsc::Receiver::try_recv) {
                match answer {
                    Ok(Ok(_reply)) => {
                        self.pending = None;
                        if let Some(target) = self.target.take() {
                            let _ = apply_success(&mut app.session, &target);
                        }
                        self.error = None;
                        self.refresh_needed = true;
                        ctx.request_repaint();
                        return;
                    }
                    Ok(Err(why)) => {
                        self.pending = None;
                        self.error = Some(why);
                    }
                    Err(mpsc::TryRecvError::Disconnected) => {
                        self.pending = None;
                        self.error = Some("Gmail Trash request was interrupted. Sync Inbox to verify.");
                    }
                    Err(mpsc::TryRecvError::Empty) => {}
                }
            }

            let Some(target) = self.target.clone() else {
                return;
            };

            if self.pending.is_none() && !target_still_matches(&app.session, &target) {
                self.reset();
                return;
            }

            let busy = self.pending.is_some();
            if !busy && ctx.input(|i| i.key_pressed(egui::Key::Escape)) {
                self.reset();
                return;
            }

            let mut open = true;
            let mut confirmed = false;
            let mut cancelled = false;
            let tokens = Tokens::get(ctx);
            egui::Window::new("Move to Gmail Trash")
                .id(egui::Id::unique("gmail-trash-confirm"))
                .collapsible(false)
                .resizable(false)
                .default_width(420.0)
                .anchor(egui::Align2::CENTER_CENTER, egui::vec2(0.0, 0.0))
                .open(&mut open)
                .show(ctx, |ui| {
                    ui.spacing_mut().item_spacing.y = 8.0;
                    ui.strong("Move this message to Gmail Trash?");
                    ui.group(|ui| {
                        ui.label(format!("Account: {}", target.email));
                        ui.label(format!("From: {}", target.sender));
                        ui.label(format!("Subject: {}", target.subject));
                        ui.weak(format!("Current folder: {}", target.folder_name));
                    });
                    ui.label(
                        "Only this message will move to Gmail Trash. You can recover it in Gmail before Gmail empties it from Trash, usually after 30 days.",
                    );
                    if target.in_deleted {
                        ui.weak("This message is already in local Deleted Items. Confirming moves Gmail's Inbox copy to Gmail Trash.");
                    } else {
                        ui.weak("Ordinary Delete only moves mail to local Deleted Items.");
                    }

                    let writer = crate::web::writer();
                    let ready = !busy && writer && !app.offline() && target_still_matches(&app.session, &target);
                    if !writer {
                        ui.weak("Switch to the active editing tab to move messages to Gmail Trash.");
                    } else if app.offline() {
                        ui.weak("Work online to move messages to Gmail Trash.");
                    }

                    if let Some(err) = self.error {
                        ui.colored_label(tokens.red, err);
                    }

                    ui.horizontal(|ui| {
                        if busy {
                            ui.spinner();
                            ui.label("Moving to Gmail Trash…");
                        } else {
                            if widgets::primary_button(ui, "Move to Gmail Trash", ready).clicked() && ready {
                                confirmed = true;
                            }
                            if widgets::plain_button(ui, "Cancel").clicked() {
                                cancelled = true;
                            }
                        }
                    });
                });

            if confirmed {
                self.begin(ctx, target);
            } else if !busy && (!open || cancelled) {
                self.reset();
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
pub use web_ui::GmailTrash;
