// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! One relay-provided window at a time. Completions travel in the same
//! encrypted mailbox PATCH as the local filing, including on a page change.
use super::*;
use serde::Deserialize;

#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
pub(super) struct Row {
    #[serde(rename = "ID")]
    id: Id,
    folder: Id,
    #[serde(rename = "UID")]
    uid: u32,
    tags: Vec<String>,
    managed: bool,
    message: Option<Message>,
}
#[derive(Default, Deserialize)]
pub(super) struct Batch {
    account: Id,
    generation: u64,
    epoch: u32,
    due: u64,
    remaining: usize,
    total: usize,
    rows: Vec<Row>,
}
#[derive(Default)]
pub(super) struct Worker {
    opening: Option<u64>,
    batch: Batch,
    done: HashSet<Id>,
    paused: bool,
    waiting_all: bool,
}
pub(super) struct Check {
    generation: u64,
    categories: Vec<String>,
}
impl Filter {
    pub(super) fn resync_filed(&mut self, app: &mut MailApp, account: Id) {
        self.stop_rescan();
        self.rescan.waiting_all = true;
        self.rescan.paused = false;
        let mb = &mut app.session.mailbox;
        mb.rescan_receipt = json!({"account":account,"all":js_sys::Date::now() as u64});
        app.session.mailbox_changed();
    }
    pub(super) fn stop_rescan(&mut self) {
        self.rescan.paused = true;
        self.active.retain(|j| {
            if j.rescan.is_some() {
                j.stop.store(true, Ordering::Relaxed);
                false
            } else {
                true
            }
        });
    }
    pub(super) fn read_rescan(&mut self, app: &mut MailApp) {
        let opening = app.session.openings();
        let incoming = crate::storage::take_rescan();
        let fresh = if self.rescan.opening != Some(opening) {
            self.rescan = Worker { opening: Some(opening), ..Default::default() };
            let raw = std::mem::take(&mut app.session.mailbox.rescan_batch);
            serde_json::from_value::<Batch>(raw).ok()
        } else {
            None
        };
        let Some(batch) = incoming.as_deref().and_then(|s| serde_json::from_str(s).ok()).or(fresh) else {
            return;
        };
        self.rescan.waiting_all = false;
        if batch.generation != self.rescan.batch.generation {
            self.stop_rescan();
            self.rescan.paused = false;
            self.rescan.done.clear();
        }
        self.rescan.done.retain(|id| batch.rows.iter().any(|r| r.id == *id));
        self.rescan.batch = batch;
    }
    fn acknowledge(&mut self, app: &mut MailApp, id: Id) {
        let w = &mut self.rescan;
        w.done.insert(id);
        let receipt = &mut app.session.mailbox.rescan_receipt;
        let all = receipt["all"].as_u64().unwrap_or_default();
        *receipt = json!({"account":w.batch.account,"generation":w.batch.generation,"done":w.done,"all":all});
        app.session.mailbox_changed();
    }
    pub(super) fn collect_rescan(&mut self, app: &mut MailApp, job: &Job, check: &Check, answer: Result<Decision>) {
        if check.generation != self.rescan.batch.generation || job.labels != neural::labels(&app.session.mailbox, job.account) {
            return;
        }
        let Some(row) = self.rescan.batch.rows.iter().find(|r| r.id == job.id) else {
            return;
        };
        let mb = &app.session.mailbox;
        let current = !self.filing.locked(job.epoch, job.uid)
            && mb.message(job.id).is_some_and(|m| {
                m.account == job.account
                    && m.message_id == job.identity
                    && m.categories == check.categories
                    && m.folder == row.folder
                    && !app.ui.scan_excluded(m)
                    && crate::list_summaries::allowed(m)
                    && mb.imap_key(m).is_some_and(|k| k.uid == job.uid && k.uid_validity == job.epoch && k.remote.eq_ignore_ascii_case("INBOX"))
            });
        if current {
            let result = answer.and_then(|(scores, _, _)| {
                if scores.is_empty() {
                    return Ok(());
                }
                neural::refile(&mut app.session, job.account, job.id, &job.labels, &scores, &row.tags, row.managed)
            });
            if let Err(reason) = result {
                self.rescan.paused = true;
                self.notice = format!("Category recheck paused. {reason}");
                return;
            }
            self.processed.insert(job.id);
        }
        self.acknowledge(app, job.id);
    }
    pub(super) fn drive_rescan(&mut self, app: &mut MailApp, account: Id, ctx: &egui::Context, now: u64) {
        let b = &self.rescan.batch;
        if b.account != account || b.rows.is_empty() || self.rescan.paused || self.rescan.waiting_all || app.syncing() {
            return;
        }
        // Resync All snapshots filed items first. Finish Inbox before returning any of them to it.
        if b.due == 0 && app.session.mailbox.neural_history.as_ref().is_some_and(|h| !h.is_completed()) {
            return;
        }
        if now < b.due {
            ctx.request_repaint_after(std::time::Duration::from_millis((b.due - now).min(1000)));
            return;
        }
        if neural::labels(&app.session.mailbox, account).is_empty() {
            return;
        }
        if app
            .session
            .mailbox
            .folder_of_kind(account, FolderKind::Inbox)
            .and_then(|id| app.session.mailbox.folder(id))
            .is_none_or(|f| f.uid_validity != b.epoch)
        {
            return;
        }
        for index in 0..self.rescan.batch.rows.len() {
            if self.active.len() >= PARALLEL || self.loading_limit() {
                break;
            }
            let Some(row) = self.rescan.batch.rows.get_mut(index) else { continue };
            let id = row.id;
            if self.rescan.done.contains(&id) || self.active.iter().any(|j| j.id == id || j.uid == row.uid) || self.queue.contains(&id) {
                continue;
            }
            if self.filing.locked(self.rescan.batch.epoch, row.uid) {
                self.acknowledge(app, id);
                continue;
            }
            let mb = &mut app.session.mailbox;
            if mb.message(id).is_none()
                && let Some(m) = row.message.take()
                && m.id == id
                && m.account == account
                && m.folder == row.folder
                && m.uid == row.uid
                && Some(m.folder) == mb.folder_of_kind(account, FolderKind::Inbox)
            {
                mb.messages.insert(id, Arc::new(m));
            }
            let Some(m) = mb.message(id).filter(|m| {
                m.folder == row.folder
                    && m.account == account
                    && (Some(m.folder) == mb.folder_of_kind(account, FolderKind::Inbox) || neural::safe_folder(mb, account, m.folder))
                    && !app.ui.scan_excluded(m)
                    && crate::list_summaries::allowed(m)
                    && mb
                        .imap_key(m)
                        .is_some_and(|k| k.uid == row.uid && k.uid_validity == self.rescan.batch.epoch && k.remote.eq_ignore_ascii_case("INBOX"))
            }) else {
                self.acknowledge(app, id);
                continue;
            };
            let check = Check { generation: self.rescan.batch.generation, categories: m.categories.clone() };
            if let Err(reason) = self.begin_check(app, account, id, JobKind::Manual, ctx, Some(check)) {
                self.notice = reason;
                self.rescan.paused = true;
                break;
            }
        }
    }
    pub(super) fn rescan_ui(&mut self, app: &MailApp, ui: &mut egui::Ui) {
        let b = &self.rescan.batch;
        if b.remaining == 0 {
            return;
        }
        let wait = b.due.saturating_sub(js_sys::Date::now() as u64).div_ceil(1000);
        let done = b.total.saturating_sub(b.remaining);
        let (total, account) = (b.total, b.account);
        ui.horizontal(|ui| {
            ui.label(format!("Category recheck · {done} of {total}"));
            if wait > 0 {
                ui.weak(format!("Starts in {wait}s"));
            } else if neural::labels(&app.session.mailbox, account).is_empty() {
                ui.weak("Waiting for a filing rule");
            }
            if self.rescan.paused {
                if ui.button("Resume recheck").clicked() {
                    self.rescan.paused = false;
                }
            } else if ui.button("Pause recheck").clicked() {
                self.stop_rescan();
            }
        });
    }
}
