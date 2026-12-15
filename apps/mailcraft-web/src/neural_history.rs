// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Older Gmail neural filtering: date-sorted counts, bounded current-page batches,
//! durable pause/resume progress and clean programmatic page navigation.
use super::*;
use crate::history_plan::{self, NavigationState};
use mailcraft_model::neural_history::{HistoryCursor, HistoryRange, HistoryRetry, HistoryRun, PAUSE_DELAY};
use serde::Deserialize;

#[derive(Clone, Debug, Deserialize)]
#[serde(rename_all = "PascalCase")]
pub(super) struct CountReply {
    pub validity: u32,
    pub total_index: usize,
    pub pages: usize,
    pub eligible: usize,
    pub cached: usize,
    #[serde(default)]
    pub oversized: usize,
    pub missing: usize,
    pub connected: bool,
    #[allow(dead_code)]
    pub oldest_date: i64,
}

#[derive(Clone, Copy, Debug, Deserialize)]
#[serde(rename_all = "PascalCase")]
struct WireCursor {
    date: i64,
    #[serde(rename = "UID")]
    uid: u32,
}

#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
struct BatchMeta {
    validity: u32,
    pages: usize,
    #[serde(default, rename = "ReadyUIDs")]
    ready_uids: Vec<u32>,
    next_cursor: Option<WireCursor>,
    next_page: Option<usize>,
    #[serde(default)]
    reload_needed: bool,
    #[serde(default)]
    done: bool,
}

struct BatchReply {
    meta: BatchMeta,
    index: mirror::Index,
}

struct CountFetch {
    opening: u64,
    account: Id,
    epoch: u32,
    range: HistoryRange,
    since: i64,
    until: i64,
    rx: mpsc::Receiver<Result<Option<CountReply>>>,
}

struct BatchFetch {
    opening: u64,
    account: Id,
    epoch: u32,
    page: usize,
    cursor: Option<HistoryCursor>,
    rx: mpsc::Receiver<Result<Option<BatchReply>>>,
}

const REOPEN_WINDOW_KEY: &str = "mailcraft.neural_history.open";

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
enum ConfirmMode {
    #[default]
    None,
    Range,
    ResyncAll,
}

#[derive(Default)]
pub(super) struct UiActions {
    pub cancel_history: bool,
    pub reset_processed: bool,
    pub resync_filed: bool,
}

pub(super) struct HistoryController {
    pub(super) range: HistoryRange,
    confirm: ConfirmMode,
    count_key: Option<(u64, Id, u32, HistoryRange)>,
    count_since: i64,
    count_until: i64,
    count_at: u64,
    count: Option<CountReply>,
    count_error: Option<String>,
    count_fetch: Option<CountFetch>,
    batch_fetch: Option<BatchFetch>,
    pub(super) scan_retry: HistoryRetry,
    pending_nav: Option<usize>,
    navigated_to: Option<usize>,
    reached_end: bool,
    known_pages: usize,
    settled_rev: (u64, u64),
    nav_note: Option<&'static str>,
}

impl Default for HistoryController {
    fn default() -> Self {
        Self {
            range: HistoryRange::default(),
            confirm: ConfirmMode::None,
            count_key: None,
            count_since: 0,
            count_until: 0,
            count_at: 0,
            count: None,
            count_error: None,
            count_fetch: None,
            batch_fetch: None,
            scan_retry: HistoryRetry::default(),
            pending_nav: None,
            navigated_to: None,
            reached_end: false,
            known_pages: 0,
            settled_rev: (0, 0),
            nav_note: None,
        }
    }
}

impl HistoryController {
    pub(super) fn take_reopen_window() -> bool {
        let Some(store) = web_sys::window().and_then(|w| w.local_storage().ok().flatten()) else {
            return false;
        };
        let reopen = store.get_item(REOPEN_WINDOW_KEY).ok().flatten().as_deref() == Some("1");
        let _ = store.remove_item(REOPEN_WINDOW_KEY);
        reopen
    }

    pub(super) fn clear_inflight(&mut self) {
        self.batch_fetch = None;
        self.pending_nav = None;
        self.navigated_to = None;
        self.reached_end = false;
        self.nav_note = None;
        self.scan_retry = HistoryRetry::default();
    }

    pub(super) fn invalidate_count(&mut self) {
        self.count_key = None;
        self.count_fetch = None;
        self.count = None;
        self.count_error = None;
    }

    fn current_count_for(&self, app: &MailApp, account: Id, range: HistoryRange) -> Option<CountReply> {
        let epoch = app
            .session
            .mailbox
            .folder_of_kind(account, FolderKind::Inbox)
            .and_then(|id| app.session.mailbox.folder(id))
            .map_or(0, |f| f.uid_validity);
        if epoch == 0 || self.count_fetch.is_some() {
            return None;
        }
        if self.count_key != Some((app.session.openings(), account, epoch, range)) {
            return None;
        }
        self.count.clone().filter(|info| info.validity == epoch)
    }

    fn note_revision(&mut self, rev: u64, now: u64) {
        if self.settled_rev.0 != rev {
            self.settled_rev = (rev, now);
        }
    }

    fn rev_settled(&self, rev: u64, now: u64) -> bool {
        self.settled_rev.0 == rev && now >= self.settled_rev.1.saturating_add(400)
    }

    pub(super) fn poll_count(&mut self, app: &MailApp, account: Id, ctx: &egui::Context, now: u64, want_fetch: bool) {
        if let Some(fetch) = &self.count_fetch {
            let answer = match fetch.rx.try_recv() {
                Ok(v) => v,
                Err(mpsc::TryRecvError::Empty) => return,
                Err(_) => Err("Gmail index count interrupted.".into()),
            };
            let Some(fetch) = self.count_fetch.take() else { return };
            let epoch = app
                .session
                .mailbox
                .folder_of_kind(account, FolderKind::Inbox)
                .and_then(|id| app.session.mailbox.folder(id))
                .map_or(0, |f| f.uid_validity);
            if fetch.opening != app.session.openings() || fetch.account != account || fetch.epoch != epoch || fetch.range != self.range {
                return;
            }
            self.count_key = Some((fetch.opening, account, epoch, fetch.range));
            self.count_since = fetch.since;
            self.count_until = fetch.until;
            self.count_at = now;
            match answer {
                Ok(Some(reply)) if reply.validity == epoch => {
                    self.known_pages = reply.pages;
                    self.count = Some(reply);
                    self.count_error = None;
                }
                Ok(Some(_)) => {
                    self.count = None;
                    self.count_error = Some("Inbox identity changed. Sync Inbox first.".into());
                }
                Ok(None) => {
                    self.count = None;
                    self.count_error = Some("Sync Inbox first to build the Gmail index.".into());
                }
                Err(e) => {
                    self.count = None;
                    self.count_error = Some(e);
                }
            }
        }
        if !want_fetch || app.offline() || self.count_fetch.is_some() {
            return;
        }
        let mb = &app.session.mailbox;
        let Some(f) = mb.folder_of_kind(account, FolderKind::Inbox).and_then(|id| mb.folder(id)).filter(|f| f.uid_validity != 0) else {
            return;
        };
        let Some(email) = mb.account(account).map(|a| a.email.clone()) else { return };
        let key = (app.session.openings(), account, f.uid_validity, self.range);
        if self.count_key == Some(key) && now < self.count_at.saturating_add(30_000) {
            return;
        }
        let now_secs = (now / 1000) as i64;
        let (since, until) = self.range.window(now_secs);
        let epoch = f.uid_validity;
        let (tx, rx) = mpsc::channel();
        self.count_fetch = Some(CountFetch { opening: app.session.openings(), account, epoch, range: self.range, since, until, rx });
        let body = json!({"Email": email, "Validity": epoch, "Since": since, "Until": until});
        let ctx = ctx.clone();
        wasm_bindgen_futures::spawn_local(async move {
            let result = match request("/store/gmail-history-count", Some(body), Arc::default(), 64 << 10).await {
                Ok(bytes) if bytes.is_empty() => Ok(None),
                Ok(bytes) => serde_json::from_slice::<CountReply>(&bytes).map(Some).map_err(|_| "Incomplete Gmail index count.".to_owned()),
                Err(e) => Err(e.to_owned()),
            };
            let _ = tx.send(result);
            ctx.request_repaint();
        });
    }

    /// Check storage health and epoch/rule validity before normal job dispatch.
    /// Returns true if history is actively running and may proceed this frame.
    pub(super) fn preflight(&mut self, app: &mut MailApp, account: Id, now: u64) -> Result<bool> {
        self.note_revision(app.session.rev(), now);
        let Some(run) = app.session.mailbox.neural_history.as_ref() else {
            self.clear_inflight();
            return Ok(false);
        };
        if !run.is_running() {
            self.clear_inflight();
            return Ok(false);
        }
        let mb = &app.session.mailbox;
        let epoch = mb.folder_of_kind(account, FolderKind::Inbox).and_then(|id| mb.folder(id)).map_or(0, |f| f.uid_validity);
        if !run.matches(account, epoch) {
            self.clear_inflight();
            if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                h.pause("Inbox identity changed. Start older Gmail filtering again after sync.");
            }
            app.session.mailbox_changed();
            return Err("Inbox identity changed. Older Gmail filter paused.".into());
        }
        if neural::labels(mb, account).is_empty() && !app.ui.neural_spam {
            self.clear_inflight();
            if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                h.pause("Add a filing category or enable spam screening, then Resume.");
            }
            app.session.mailbox_changed();
            return Err("Older Gmail filter paused: no filing categories or spam screening enabled.".into());
        }
        if let Some(blocker) = history_plan::active_draft_blocker(app.session.composing_count(), app.session.signature_edit.is_some()) {
            self.clear_inflight();
            if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                h.pause(blocker.pause_message());
            }
            app.session.mailbox_changed();
            return Err(blocker.pause_message().into());
        }
        let status = crate::storage::status();
        if !matches!(status, "Synced" | "Saving…") {
            self.clear_inflight();
            if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                h.pause("Mailbox save needs attention. Resolve storage status, then Resume.");
            }
            app.session.mailbox_changed();
            return Err("Older Gmail filter paused because mailbox saving failed.".into());
        }
        Ok(true)
    }

    pub(super) fn maybe_complete(&mut self, app: &mut MailApp, active_history_jobs: bool, notice: &mut String) {
        if !self.reached_end || active_history_jobs {
            return;
        }
        if app.session.mailbox.neural_history.as_ref().is_some_and(|h| h.is_running() && h.pending.is_empty()) {
            if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                h.complete();
            }
            self.clear_inflight();
            self.invalidate_count();
            app.session.mailbox_changed();
            *notice = "Older Gmail filtering complete.".into();
        }
    }

    pub(super) fn poll_batch(&mut self, app: &mut MailApp, account: Id, ctx: &egui::Context, now: u64, notice: &mut String) {
        let Some(run) = app.session.mailbox.neural_history.as_ref().filter(|h| h.is_running()) else {
            self.batch_fetch = None;
            return;
        };
        let epoch = run.epoch;
        let current_page = crate::web::page_number();
        if let Some(fetch) = &self.batch_fetch {
            let answer = match fetch.rx.try_recv() {
                Ok(v) => v,
                Err(mpsc::TryRecvError::Empty) => return,
                Err(_) => Err("Gmail history batch interrupted.".into()),
            };
            let Some(fetch) = self.batch_fetch.take() else { return };
            let still_matches = fetch.account == account
                && app.session.openings() == fetch.opening
                && app
                    .session
                    .mailbox
                    .neural_history
                    .as_ref()
                    .is_some_and(|h| h.is_running() && h.matches(account, fetch.epoch) && h.cursor == fetch.cursor && current_page == fetch.page);
            if !still_matches {
                return;
            }
            match answer {
                Ok(None) => {
                    if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                        h.pause("Gmail index is unavailable. Sync Inbox, then Resume.");
                    }
                    app.session.mailbox_changed();
                    *notice = "Gmail index unavailable. Older Gmail filter paused.".into();
                }
                Ok(Some(reply)) => {
                    self.scan_retry = HistoryRetry::default();
                    self.known_pages = reply.meta.pages;
                    if reply.meta.validity != epoch || reply.index.validity != epoch {
                        if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                            h.pause("Inbox identity changed. Sync Inbox, then Resume.");
                        }
                        app.session.mailbox_changed();
                        *notice = "Inbox identity changed. Older Gmail filter paused.".into();
                        return;
                    }
                    let mut batch_uids = reply.meta.ready_uids;
                    let row_uids: Vec<u32> = reply.index.rows.iter().map(|r| r.uid).collect();
                    if !reply.index.rows.is_empty() {
                        let accepted: Result<()> = (|| {
                            let req = sync_request(&app.session, account).map_err(|_| "Inbox unavailable".to_owned())?;
                            let delta = mirror::delta(&req, reply.index, false).map_err(str::to_owned)?;
                            if !delta.new.is_empty() {
                                let sync = SyncResult { account, email: req.account.email, folders: vec![delta], ..Default::default() };
                                apply_sync(&mut app.session, sync).map_err(|_| "Could not load older Gmail batch.".to_owned())?;
                            }
                            Ok(())
                        })();
                        if let Err(err) = accepted {
                            self.scan_retry.fail(now);
                            *notice = err.clone();
                            if self.scan_retry.delay >= PAUSE_DELAY
                                && let Some(h) = app.session.mailbox.neural_history.as_mut()
                            {
                                h.pause(format!("Paused after repeated errors: {err}"));
                                app.session.mailbox_changed();
                            }
                            return;
                        }
                    }
                    batch_uids.extend(row_uids);
                    let next_cursor = reply.meta.next_cursor.map(|c| HistoryCursor { date: c.date, uid: c.uid });
                    let Some(completed) = app.session.mailbox.neural_history.as_mut().map(|h| {
                        h.enqueue_batch(&batch_uids, next_cursor);
                        if reply.meta.reload_needed {
                            h.pause("Inbox page shifted. Reload this page and click Resume.");
                            return Err("Inbox page shifted. Reload and click Resume.");
                        }
                        if reply.meta.done && batch_uids.is_empty() && h.pending.is_empty() {
                            h.complete();
                            return Ok(true);
                        }
                        Ok(false)
                    }) else {
                        return;
                    };
                    match completed {
                        Err(msg) => {
                            *notice = msg.into();
                            app.session.mailbox_changed();
                            return;
                        }
                        Ok(true) => {
                            self.pending_nav = None;
                            self.reached_end = false;
                            self.invalidate_count();
                            *notice = "Older Gmail filtering complete.".into();
                        }
                        Ok(false) => {
                            if reply.meta.done && reply.meta.next_page.is_none() {
                                self.reached_end = true;
                            }
                            if let Some(target) = reply.meta.next_page {
                                self.pending_nav = Some(target);
                            }
                        }
                    }
                    app.session.mailbox_changed();
                }
                Err(err) => {
                    if history_plan::is_reconnect_error(&err) {
                        if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                            h.pause("Inbox changed on server. Sync Inbox, then Resume.");
                        }
                        app.session.mailbox_changed();
                        *notice = err;
                        return;
                    }
                    self.scan_retry.fail(now);
                    *notice = err.clone();
                    if self.scan_retry.delay >= PAUSE_DELAY
                        && let Some(h) = app.session.mailbox.neural_history.as_mut()
                    {
                        h.pause(format!("Paused after repeated errors: {err}"));
                        app.session.mailbox_changed();
                    }
                }
            }
        }

        // Only fetch a bounded batch when on the target page and ready for more work.
        let Some((run_page, run_since, run_until, run_cursor, room, pending_len, retry_waiting)) = app
            .session
            .mailbox
            .neural_history
            .as_ref()
            .filter(|h| h.is_running())
            .map(|h| (h.page, h.since, h.until, h.cursor, h.room(), h.pending.len(), h.has_retry_waiting()))
        else {
            return;
        };
        if run_page != current_page
            || self.pending_nav.is_some()
            || self.reached_end
            || self.batch_fetch.is_some()
            || now < self.scan_retry.due
            || app.offline()
            || app.syncing()
            || crate::storage::pending()
            || crate::storage::status() != "Synced"
        {
            return;
        }
        if room == 0 || (pending_len > 0 && (pending_len >= 16 || retry_waiting)) {
            return;
        }
        let Some(inbox) = app.session.mailbox.folder_of_kind(account, FolderKind::Inbox) else { return };
        let Some(email) = app.session.mailbox.account(account).map(|a| a.email.clone()) else { return };
        let mut known: Vec<u32> = app.session.mailbox.messages_in(inbox).map(|m| m.uid).filter(|uid| *uid != 0).collect();
        known.sort_unstable();
        known.dedup();
        if known.len() > 1024 {
            if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                h.pause("Current Inbox page holds too many messages. Reload and Resume.");
                app.session.mailbox_changed();
            }
            return;
        }
        let mut body = json!({
            "Email": email,
            "Validity": epoch,
            "Since": run_since,
            "Until": run_until,
            "Page": current_page,
            "Limit": room,
            "KnownUIDs": known,
        });
        if let Some(cur) = run_cursor {
            body["CursorDate"] = json!(cur.date);
            body["CursorUID"] = json!(cur.uid);
        }
        let (tx, rx) = mpsc::channel();
        self.batch_fetch = Some(BatchFetch { opening: app.session.openings(), account, epoch, page: current_page, cursor: run_cursor, rx });
        let ctx = ctx.clone();
        wasm_bindgen_futures::spawn_local(async move {
            let result = match request("/store/gmail-history-batch", Some(body), Arc::default(), 9 << 20).await {
                Ok(bytes) if bytes.is_empty() => Ok(None),
                Ok(bytes) => {
                    let meta = serde_json::from_slice::<BatchMeta>(&bytes).map_err(|_| "Incomplete Gmail history batch.".to_owned());
                    let index = serde_json::from_slice::<mirror::Index>(&bytes).map_err(|_| "Incomplete Gmail history rows.".to_owned());
                    match (meta, index) {
                        (Ok(meta), Ok(index)) => Ok(Some(BatchReply { meta, index })),
                        (Err(e), _) | (_, Err(e)) => Err(e),
                    }
                }
                Err(e) => Err(e.to_owned()),
            };
            let _ = tx.send(result);
            ctx.request_repaint();
        });
    }

    pub(super) fn maybe_navigate(
        &mut self,
        app: &mut MailApp,
        now: u64,
        active_jobs: bool,
        filter_subview_open: bool,
        window_open: bool,
        notice: &mut String,
    ) {
        self.nav_note = None;
        let current_page = crate::web::page_number();
        let Some((pending_empty, run_page)) =
            app.session.mailbox.neural_history.as_ref().filter(|h| h.is_running()).map(|h| (h.pending.is_empty(), h.page))
        else {
            return;
        };
        if !pending_empty {
            return;
        }
        if let Some(target) = self.pending_nav
            && target != run_page
        {
            if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                h.page = target;
            }
            self.pending_nav = None;
            app.session.mailbox_changed();
            self.note_revision(app.session.rev(), now);
            return;
        }
        let target_page = run_page;
        if target_page == current_page {
            self.pending_nav = None;
            self.navigated_to = None;
            return;
        }
        let state = NavigationState {
            writer: crate::web::writer(),
            clean: crate::web::clean(),
            settled: self.rev_settled(app.session.rev(), now),
            syncing: app.syncing(),
            offline: app.offline(),
            active_jobs,
            composing_drafts: app.session.composing_count(),
            editing_signature: app.session.signature_edit.is_some(),
            dialog_open: app.dialog.is_some(),
            filter_subview_open,
            target_page,
        };
        if let Some(blocker) = history_plan::navigation_blocker(state) {
            if blocker.should_auto_pause() {
                if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                    h.pause(blocker.pause_message());
                }
                app.session.mailbox_changed();
                *notice = blocker.pause_message().to_owned();
            } else {
                self.nav_note = Some(blocker.pause_message());
            }
            return;
        }
        if self.navigated_to == Some(target_page) {
            return;
        }
        let Some(window) = web_sys::window() else { return };
        if window_open && let Ok(Some(store)) = window.local_storage() {
            let _ = store.set_item(REOPEN_WINDOW_KEY, "1");
        }
        let current_query = window.location().search().unwrap_or_default();
        let next_search = history_plan::page_search(&current_query, target_page);
        self.navigated_to = Some(target_page);
        let _ = window.location().set_search(&next_search);
    }

    pub(super) fn ui(
        &mut self,
        app: &mut MailApp,
        account: Id,
        ui: &mut egui::Ui,
        has_rules_or_spam: bool,
        actions: &mut UiActions,
        notice: &mut String,
    ) {
        let writer = crate::web::writer();
        let now = js_sys::Date::now() as u64;
        let run = app.session.mailbox.neural_history.clone();
        let want_count = run.as_ref().is_none_or(HistoryRun::is_completed);
        self.poll_count(app, account, ui.ctx(), now, want_count);

        egui::CollapsingHeader::new("Filter older Gmail")
            .id_salt("neural-history-section")
            .default_open(run.as_ref().is_some_and(|h| !h.is_completed()) || self.confirm != ConfirmMode::None)
            .show(ui, |ui| {
                ui.spacing_mut().item_spacing.y = 6.;
                if let Some(active) = &run
                    && !active.is_completed()
                {
                    let pages = self.known_pages.max(active.page + 1);
                    let status_text = if active.is_running() {
                        format!("Running · {} · Page {} of {}", active.range.label(), active.page + 1, pages)
                    } else {
                        format!("Paused · {} · Page {} of {}", active.range.label(), active.page + 1, pages)
                    };
                    ui.horizontal(|ui| {
                        if active.is_running() {
                            ui.spinner();
                        }
                        ui.strong(status_text);
                    });
                    let processed = active.processed_count();
                    let total_label = active.total.max(processed);
                    let detail = if active.skipped > 0 {
                        if active.junk > 0 {
                            format!(
                                "{processed} of {total_label} ({} checked · {} filed · {} junk · {} skipped)",
                                active.checked, active.filed, active.junk, active.skipped
                            )
                        } else {
                            format!(
                                "{processed} of {total_label} ({} checked · {} filed · {} skipped)",
                                active.checked, active.filed, active.skipped
                            )
                        }
                    } else if active.junk > 0 {
                        format!("{} of {total_label} checked · {} filed · {} junk", active.checked, active.filed, active.junk)
                    } else {
                        format!("{} of {total_label} checked · {} filed", active.checked, active.filed)
                    };
                    ui.add(egui::ProgressBar::new(active.fraction()).desired_width(ui.available_width()).text(detail));
                    let draft_open = history_plan::active_draft_blocker(app.session.composing_count(), app.session.signature_edit.is_some());
                    if !active.pause_reason.is_empty() {
                        ui.label(&active.pause_reason);
                    } else if let Some(note) = self.nav_note {
                        ui.weak(note);
                    }
                    ui.horizontal(|ui| {
                        if active.is_running() {
                            if ui.add_enabled(writer, egui::Button::new("Pause")).clicked() {
                                actions.cancel_history = true;
                                self.clear_inflight();
                                if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                                    h.pause("Paused by user.");
                                }
                                app.session.mailbox_changed();
                                *notice = "Older Gmail filter paused. Progress is saved.".into();
                                ui.ctx().request_repaint();
                            }
                        } else {
                            let can_resume = writer && has_rules_or_spam && !app.offline() && draft_open.is_none();
                            if mailcraft_ui_egui::widgets::primary_button(ui, "Resume", can_resume).clicked() && can_resume {
                                self.clear_inflight();
                                if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                                    h.resume();
                                }
                                app.session.mailbox_changed();
                                *notice = "Resumed older Gmail filter.".into();
                                ui.ctx().request_repaint();
                            }
                        }
                        if ui
                            .add_enabled(writer, egui::Button::new("Clear progress"))
                            .on_hover_text("Discard saved progress so you can pick another date range.")
                            .clicked()
                        {
                            actions.cancel_history = true;
                            self.clear_inflight();
                            self.confirm = ConfirmMode::None;
                            app.session.mailbox.neural_history = None;
                            app.session.mailbox_changed();
                            self.invalidate_count();
                            *notice = "Cleared older Gmail filter progress.".into();
                            ui.ctx().request_repaint();
                        }
                    });
                    return;
                }

                if let Some(done) = &run
                    && done.is_completed()
                {
                    ui.horizontal_wrapped(|ui| {
                        ui.strong(format!(
                            "Completed ({}) · {} checked · {} filed · {} junk · {} skipped",
                            done.range.label(),
                            done.checked,
                            done.filed,
                            done.junk,
                            done.skipped
                        ));
                        if ui.add_enabled(writer, egui::Button::new("Dismiss")).clicked() {
                            app.session.mailbox.neural_history = None;
                            app.session.mailbox_changed();
                            self.invalidate_count();
                        }
                    });
                }

                ui.weak("Filter older Gmail Inbox messages in date order using your local rules. Incoming mail keeps priority and Gmail is never modified.");
                ui.horizontal_wrapped(|ui| {
                    ui.strong("Range:");
                    for option in HistoryRange::ALL {
                        if ui.selectable_value(&mut self.range, option, option.short_label()).changed() {
                            self.confirm = ConfirmMode::None;
                            self.invalidate_count();
                            ui.ctx().request_repaint();
                        }
                    }
                    if ui
                        .add_enabled(!app.offline() && self.count_fetch.is_none(), egui::Button::new("Refresh"))
                        .on_hover_text("Recount eligible messages from the complete Gmail index")
                        .clicked()
                    {
                        self.confirm = ConfirmMode::None;
                        self.invalidate_count();
                        ui.ctx().request_repaint();
                    }
                });

                let draft_open = history_plan::active_draft_blocker(app.session.composing_count(), app.session.signature_edit.is_some());
                let filed_count = history_plan::filed_message_count(&app.session.mailbox, account);
                let fresh_count = self.current_count_for(app, account, self.range);
                let base_ready = writer
                    && has_rules_or_spam
                    && draft_open.is_none()
                    && !app.offline()
                    && !app.syncing()
                    && crate::storage::status() == "Synced";

                if self.count_fetch.is_some() {
                    ui.horizontal(|ui| {
                        ui.spinner();
                        ui.weak(if self.confirm == ConfirmMode::ResyncAll {
                            "Counting complete Gmail Inbox for Resync All…"
                        } else {
                            "Counting eligible Gmail Inbox messages…"
                        });
                    });
                } else if let Some(err) = self.count_error.clone() {
                    ui.label(err);
                } else if let Some(info) = fresh_count.clone() {
                    if info.eligible == 0 {
                        ui.weak(format!(
                            "No eligible Inbox messages found in {} ({} total in Gmail index; drafts and filed mail are excluded).",
                            self.range.label(),
                            info.total_index
                        ));
                    } else {
                        let ready_local = info.cached + info.oversized;
                        let body_summary = if info.missing == 0 {
                            if info.oversized == 0 {
                                "all bodies cached".to_owned()
                            } else {
                                format!("no download needed: {} cached · {} header-only (>8 MiB)", info.cached, info.oversized)
                            }
                        } else {
                            let local_part = if info.oversized > 0 {
                                format!("{ready_local} no download needed ({} cached · {} header-only)", info.cached, info.oversized)
                            } else {
                                format!("{} cached", info.cached)
                            };
                            if info.connected {
                                format!("{local_part} · {} will download on demand", info.missing)
                            } else {
                                format!("{local_part} · {} missing bodies (Gmail paused)", info.missing)
                            }
                        };
                        ui.label(format!(
                            "{} eligible Inbox {} across {} {} ({body_summary}).",
                            info.eligible,
                            if info.eligible == 1 { "message" } else { "messages" },
                            info.pages.max(1),
                            if info.pages <= 1 { "page" } else { "pages" }
                        ));
                        if !info.connected && info.missing == 0 {
                            ui.weak("Gmail sync is paused, and no body downloads are needed for this range. Jev still uses API credits.");
                        }
                    }
                }

                if let Some(blocker) = draft_open {
                    ui.weak(blocker.pause_message());
                }

                match self.confirm {
                    ConfirmMode::Range => {
                        if let Some(info) = fresh_count.filter(|c| c.eligible > 0) {
                            ui.group(|ui| {
                                ui.strong("Credit usage warning");
                                ui.label(history_plan::credit_warning(
                                    info.eligible,
                                    self.range,
                                    app.ui.neural_spam && app.ui.neural_luna_review,
                                    info.connected,
                                    info.missing,
                                ));
                                ui.weak("Excluded addresses, verification codes, drafts and already-filed mail are skipped. Progress is saved in your encrypted mailbox so you can Pause and Resume anytime.");
                                ui.horizontal(|ui| {
                                    if mailcraft_ui_egui::widgets::primary_button(
                                        ui,
                                        &format!("Start filtering ({})", info.eligible),
                                        base_ready,
                                    )
                                    .clicked()
                                        && base_ready
                                    {
                                        let epoch = info.validity;
                                        let new_run = HistoryRun::start(
                                            account,
                                            epoch,
                                            self.range,
                                            self.count_since,
                                            self.count_until,
                                            info.eligible as u32,
                                        );
                                        app.session.mailbox.neural_history = Some(new_run);
                                        app.session.mailbox_changed();
                                        self.confirm = ConfirmMode::None;
                                        self.clear_inflight();
                                        self.known_pages = info.pages;
                                        *notice = format!("Started older Gmail filter ({}).", self.range.label());
                                        ui.ctx().request_repaint();
                                    }
                                    if mailcraft_ui_egui::widgets::plain_button(ui, "Cancel").clicked() {
                                        self.confirm = ConfirmMode::None;
                                    }
                                });
                            });
                        } else {
                            self.confirm = ConfirmMode::None;
                        }
                    }
                    ConfirmMode::ResyncAll => {
                        let all_info = self.current_count_for(app, account, HistoryRange::All);
                        ui.group(|ui| {
                            ui.strong("Confirm Resync All · uses API credits");
                            if self.range != HistoryRange::All {
                                self.confirm = ConfirmMode::None;
                            } else if self.count_fetch.is_some() {
                                ui.weak("Waiting for the complete Gmail Inbox count before confirming…");
                                if mailcraft_ui_egui::widgets::plain_button(ui, "Cancel").clicked() {
                                    self.confirm = ConfirmMode::None;
                                }
                            } else if let Some(info) = all_info {
                                ui.label(history_plan::resync_all_warning(
                                    info.eligible,
                                    filed_count,
                                    app.ui.neural_spam && app.ui.neural_luna_review,
                                    info.connected,
                                    info.missing,
                                ));
                                ui.weak("Earlier in-session processed markers are cleared. Excluded addresses, verification codes and drafts remain protected. Gmail is never modified.");
                                let has_work = info.eligible > 0 || filed_count > 0;
                                if !has_work {
                                    ui.weak("No eligible Inbox messages or previously filed messages found to resync.");
                                }
                                let can_confirm = base_ready && has_work;
                                ui.horizontal(|ui| {
                                    if mailcraft_ui_egui::widgets::primary_button(ui, "Confirm Resync All", can_confirm).clicked() && can_confirm {
                                        actions.reset_processed = true;
                                        actions.resync_filed = true;
                                        self.confirm = ConfirmMode::None;
                                        self.clear_inflight();
                                        self.known_pages = info.pages;
                                        if info.eligible > 0 {
                                            let new_run = HistoryRun::start(
                                                account,
                                                info.validity,
                                                HistoryRange::All,
                                                0,
                                                0,
                                                info.eligible as u32,
                                            );
                                            app.session.mailbox.neural_history = Some(new_run);
                                        } else {
                                            app.session.mailbox.neural_history = None;
                                        }
                                        app.session.mailbox_changed();
                                        *notice = "Started Resync All for Gmail Inbox and previously filed mail.".into();
                                        ui.ctx().request_repaint();
                                    }
                                    if mailcraft_ui_egui::widgets::plain_button(ui, "Cancel").clicked() {
                                        self.confirm = ConfirmMode::None;
                                    }
                                });
                            } else {
                                ui.weak("Sync Inbox first so MailCraft can count the complete Gmail Inbox before Resync All.");
                                if mailcraft_ui_egui::widgets::plain_button(ui, "Cancel").clicked() {
                                    self.confirm = ConfirmMode::None;
                                }
                            }
                        });
                    }
                    ConfirmMode::None => {
                        ui.horizontal_wrapped(|ui| {
                            if let Some(info) = fresh_count.clone()
                                && info.eligible > 0
                                && ui
                                    .add_enabled(base_ready, egui::Button::new(format!("Start older Gmail filter ({})…", info.eligible)))
                                    .on_hover_text("Review API credit usage before starting")
                                    .clicked()
                            {
                                self.confirm = ConfirmMode::Range;
                            }
                            let resync_possible = fresh_count.as_ref().is_some_and(|c| c.total_index > 0) || filed_count > 0;
                            if ui
                                .add_enabled(base_ready && resync_possible, egui::Button::new("Resync All…"))
                                .on_hover_text("Switch to All, recount the complete Inbox, and confirm re-evaluating Inbox plus previously filed Gmail with the latest rules.")
                                .clicked()
                            {
                                self.range = HistoryRange::All;
                                self.confirm = ConfirmMode::ResyncAll;
                                self.invalidate_count();
                                ui.ctx().request_repaint();
                            }
                        });
                    }
                }
            });
    }
}
