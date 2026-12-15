// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! One browser session renders Inbox headers. The server owns durable content and download pacing.
use crate::wire::Result;
use mailcraft_model::{
    FlagStatus, FolderKind, Id,
    sync::{FolderDelta, GraphFetchResult, GraphFetched, ImapFetchKey, SyncRequest, SyncResult},
};
use mailcraft_ui_egui::{MailApp, Services};
use serde::Deserialize;
use serde_json::{Value, json};
use std::{
    collections::HashSet,
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
        mpsc,
    },
};
use wasm_bindgen::JsCast;
use wasm_bindgen_futures::{JsFuture, spawn_local};
use web_sys::{Headers, RequestInit, Response};

pub const TOO_LARGE: &str = "This message exceeds the 8 MiB browser limit. Open it in Gmail.";
const LOST: &str = "Gmail mirror unavailable. Check the relay and sync again.";
const INVALID: &str = "Incomplete Gmail Inbox index. Sync again.";
pub(crate) async fn request(path: &str, body: Option<Value>, cancel: Arc<AtomicBool>, limit: usize) -> Result<Vec<u8>> {
    let w = web_sys::window().ok_or(LOST)?;
    let watch = crate::fetch::Watch::start(&w, cancel, Some(if path == "/tunnel/jev" { 30_000 } else { 160_000 })).map_err(|_| LOST)?;
    let h = Headers::new().map_err(|_| LOST)?;
    h.set("X-Personal-Mail", "1").map_err(|_| LOST)?;
    if matches!(path, "/tunnel/jev" | "/tunnel/identity") {
        crate::storage::guard_ai(&h)?;
    }
    let init = RequestInit::new();
    init.set_cache(web_sys::RequestCache::NoStore);
    init.set_mode(web_sys::RequestMode::SameOrigin);
    init.set_redirect(web_sys::RequestRedirect::Error);
    init.set_signal(Some(&watch.controller.signal()));
    if let Some(v) = body {
        init.set_method("POST");
        h.set("Content-Type", "application/json").map_err(|_| LOST)?;
        init.set_body(&v.to_string().into());
    }
    init.set_headers(&h);
    let resp: Response = JsFuture::from(w.fetch_with_str_and_init(path, &init)).await.map_err(|_| LOST)?.dyn_into().map_err(|_| LOST)?;
    match resp.status() {
        200 => crate::fetch::body(&resp, limit).await.map_err(|_| LOST),
        204 => Ok(Vec::new()),
        428 | 422 if matches!(path, "/store/gmail-prepare" | "/store/gmail-start") => Err(crate::relay::AUTH),
        429 => Err("Rate limit reached. Try again later."),
        502 | 503 if path == "/tunnel/jev" => Err("TypeSafe is unavailable. Check Jev on the relay."),
        507 if path == "/store/gmail-attachments" => Err("Attachment storage is full. The original message is still available in Gmail."),
        413 if path == "/store/gmail-attachments" => Err("The message exceeds the server limit of 32 MiB. Open it in Gmail."),
        413 => Err(TOO_LARGE),
        409 if path == "/store/filing" => Err("Mail or rules changed. Reopen Learned Filing and preview again."),
        422 if path == "/store/filing" => Err("Check the sender or subject, or choose another scope. Threads need message IDs."),
        409 if path.starts_with("/tunnel/") => Err("Settings changed. Finish saving or reopen the latest settings before retrying."),
        409 => Err("Use Sync Inbox to reconnect Gmail and download this message."),
        _ => Err(LOST),
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
pub struct Index {
    pub validity: u32,
    total: usize,
    pub rows: Vec<Row>,
}
#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
pub struct Row {
    #[serde(rename = "UID")]
    pub uid: u32,
    flags: Option<Vec<String>>,
    header: String,
}

pub async fn arrivals(email: &str, epoch: u32, after: u32, limit: usize) -> Result<Index> {
    let request_body = json!({"Email":email,"Validity":epoch,"After":after,"Limit":limit});
    let bytes = request("/store/gmail-arrivals", Some(request_body), Arc::default(), 9 << 20).await?;
    let data: Index = serde_json::from_slice(&bytes).map_err(|_| INVALID)?;
    if data.validity != epoch
        || data.rows.len() > limit
        || data.rows.first().is_some_and(|row| row.uid <= after)
        || data.rows.windows(2).any(|pair| pair.first().map(|m| m.uid) >= pair.last().map(|m| m.uid))
    {
        return Err(INVALID);
    }
    Ok(data)
}

pub async fn index(req: &SyncRequest, start: bool, cancel: Arc<AtomicBool>) -> Result<Option<Index>> {
    let known: Vec<_> =
        req.folders.iter().find(|f| f.kind == FolderKind::Inbox).into_iter().flat_map(|f| f.known_uids.iter().copied()).take(200).collect();
    let mut data = json!({"Email":req.account.email,"Page":crate::web::page_number(),"KnownUIDs":known});
    let path = if start {
        if !req.access_token.is_empty() {
            return Err("Use a Gmail app password for background sync.");
        }
        if !crate::relay::uses_saved_login(&req.account) && !req.password.is_empty() {
            data["Password"] = Value::String(req.password.split_whitespace().collect());
        }
        "/store/gmail-start"
    } else {
        "/store/gmail-index"
    };
    let bytes = request(path, Some(data), cancel, 8 << 20).await?;
    if bytes.is_empty() {
        return Ok(None);
    }
    serde_json::from_slice(&bytes).map(Some).map_err(|_| INVALID)
}
pub fn delta(req: &SyncRequest, index: Index, fresh: bool) -> Result<FolderDelta> {
    let inbox = req.folders.iter().find(|f| f.kind == FolderKind::Inbox);
    if index.validity == 0 || inbox.is_some_and(|f| f.uid_validity != 0 && f.uid_validity != index.validity) {
        return Err(INVALID);
    }
    if index.rows.len() > 200 {
        return Err(INVALID);
    }
    let same = inbox.filter(|f| f.uid_validity == index.validity);
    let known: HashSet<u32> = same.into_iter().flat_map(|f| f.known_uids.iter().copied()).collect();
    let mut seen = HashSet::new();
    let mut out = FolderDelta {
        id: inbox.map(|f| f.id),
        remote: "INBOX".into(),
        kind: FolderKind::Inbox,
        uid_validity: index.validity,
        complete: fresh && index.rows.len() == index.total,
        left_out: index.rows.len() < index.total,
        ..Default::default()
    };
    for row in index.rows {
        let uid = row.uid;
        if uid == 0 || !seen.insert(uid) {
            return Err(INVALID);
        }
        out.uid_seen = out.uid_seen.max(uid);
        if out.uid_from == 0 || uid < out.uid_from {
            out.uid_from = uid;
        }
        let flags = crate::snapshot::remote(uid, row.flags.as_deref());
        if known.contains(&uid) {
            if fresh {
                out.flags.push(flags);
            }
            continue;
        }
        let raw = mailcraft_charset::base64::STANDARD.decode(row.header).map_err(|_| INVALID)?;
        if raw.is_empty() || raw.len() > 256 << 10 {
            return Err(INVALID);
        }
        let mut m = mailcraft_mime_model::parse(&raw);
        m.uid = uid;
        m.read = flags.read;
        m.answered = flags.answered;
        m.draft = flags.draft;
        m.flag = if flags.flagged { FlagStatus::Flagged } else { FlagStatus::None };
        m.received = m.date;
        m.unfetched = true;
        m.attachments_on_server =
            m.headers.iter().any(|(k, v)| k.eq_ignore_ascii_case("Content-Type") && v.to_ascii_lowercase().contains("multipart/mixed"));
        m.original = None;
        out.new.push(m);
    }
    // Absence on a page never means deletion.
    Ok(out)
}

pub fn install(services: &mut Services, ctx: &egui::Context) {
    let wake = ctx.clone();
    services.imap_fetch = Some(Box::new(move |job| {
        let (tx, rx) = mpsc::channel();
        let ctx = wake.clone();
        spawn_local(async move {
            let req = job.request;
            let mut result = GraphFetchResult { account: req.account.id, email: req.account.email.clone(), ..Default::default() };
            let mut left = 16 << 20;
            for id in req.ids {
                if job.cancel.load(Ordering::Relaxed) {
                    break;
                }
                let Some(key) = ImapFetchKey::read(&id).filter(|k| k.remote.eq_ignore_ascii_case("INBOX")) else {
                    result.failed.push(id);
                    continue;
                };
                let data = json!({"Email":req.account.email,"Validity":key.uid_validity,"UID":key.uid});
                match request("/store/gmail-message", Some(data), job.cancel.clone(), left.min(8 << 20)).await {
                    Ok(mime) if !mime.is_empty() => {
                        left -= mime.len();
                        result.fetched.push(GraphFetched { id, mime });
                    }
                    err => {
                        result.failed.push(id);
                        result.errors.push(err.err().unwrap_or(LOST).to_owned());
                        break;
                    }
                }
            }
            let _ = tx.send(result);
            ctx.request_repaint();
        });
        rx
    }));
}

#[derive(Deserialize, Default)]
#[serde(rename_all = "PascalCase")]
pub(crate) struct Status {
    state: String,
    total: usize,
    headers: usize,
    stored: usize,
    large: usize,
    #[serde(default)]
    revision: String,
    #[serde(default)]
    validity: u32,
}
#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
struct Comparison {
    lists: Option<mailcraft_engine::list::ListWindows>,
    revision: String,
    validity: u32,
    total: usize,
    rows: Vec<Row>,
    flags: Vec<crate::snapshot::FlagRow>,
    removed: Vec<u32>,
    reset: bool,
    more: bool,
}
struct Check {
    owner: (u64, Id),
    epoch: u32,
    requested: Vec<u32>,
    rx: mpsc::Receiver<Result<Option<Comparison>>>,
}

#[derive(Default)]
pub struct Monitor {
    feed: Option<crate::cache_events::Feed>,
    reconnect: f64,
    delay: f64,
    comparison_due: f64,
    wake_filter: bool,
    next: f64,
    progress: Status,
    pending: Option<mpsc::Receiver<Result<Status>>>,
    check: Option<Check>,
    seen: Option<String>,
    owner: Option<(u64, Id)>,
    reset: bool,
    comparison_failed: bool,
    restored_list: bool,
}
impl Monitor {
    pub fn take_wakeup(&mut self) -> bool {
        std::mem::take(&mut self.wake_filter)
    }
    pub fn force_refresh(&mut self) {
        self.seen = None;
        self.comparison_due = 0.;
        self.next = 0.;
        self.comparison_failed = false;
    }
    fn events(&mut self, ctx: &egui::Context, now: f64) {
        if self.feed.is_none() && now >= self.reconnect {
            self.feed = crate::cache_events::Feed::open(ctx, now);
            if self.feed.is_none() {
                self.reconnect = now + 30000.;
            }
        }
        if let Some(feed) = &mut self.feed {
            let initial = !feed.ready;
            if let Some(status) = feed.take(now) {
                self.wake_filter |= initial || status.revision != self.progress.revision;
                self.progress = status;
                self.delay = 0.;
                self.pending = None;
                self.next = 0.;
            }
            if feed.disconnected(now) {
                self.feed = None;
                self.delay = (self.delay * 2.).clamp(1000., 30000.);
                self.reconnect = now + self.delay;
            } else {
                // Check again even when no input or message wakes the canvas.
                ctx.request_repaint_after(std::time::Duration::from_secs(if feed.ready { 30 } else { 10 }));
                if feed.ready || (self.pending.is_none() && self.delay == 0.) {
                    return;
                }
            }
        }
        // A proxy that blocks upgrades can still use the same HTTP status contract.
        ctx.request_repaint_after(std::time::Duration::from_secs(1));
        if let Some(Ok(result)) = self.pending.as_ref().map(mpsc::Receiver::try_recv) {
            self.pending = None;
            if let Ok(status) = result {
                self.wake_filter = true;
                self.progress = status;
            } else {
                self.progress.state = "Offline".into();
            }
        }
        if self.pending.is_none() && now >= self.next {
            self.next = now + 30000.;
            let (tx, rx) = mpsc::channel();
            self.pending = Some(rx);
            let ctx = ctx.clone();
            spawn_local(async move {
                let status =
                    request("/store/gmail-status", None, Arc::default(), 4096).await.and_then(|b| serde_json::from_slice(&b).map_err(|_| INVALID));
                let _ = tx.send(status);
                ctx.request_repaint();
            });
        }
    }
    pub fn active(&self) -> bool {
        !self.reset && matches!(self.progress.state.as_str(), "Connecting" | "Indexing" | "Syncing")
    }
    pub fn reset_required(&self) -> bool {
        self.reset
    }
    fn reconcile(&mut self, app: &mut MailApp, check: Check, reply: Comparison) -> Result<()> {
        let account = check.owner.1;
        if self.owner != Some(check.owner) || app.syncing() {
            return Err(INVALID);
        }
        if reply.reset || reply.validity != check.epoch {
            self.reset = true;
            return Err(INVALID);
        }
        if reply.revision.is_empty() || (!self.progress.revision.is_empty() && self.progress.revision != reply.revision) {
            return Err(INVALID);
        }
        let req = mailcraft_engine::cmd::account::sync_request(&app.session, account).map_err(|_| INVALID)?;
        let page = Index { validity: reply.validity, total: reply.total, rows: reply.rows };
        let mut folder = delta(&req, page, false)?;
        if !crate::snapshot::merge(&app.session.mailbox, account, &mut folder, &check.requested, reply.flags, reply.removed) {
            return Err(INVALID);
        }
        // Paused sign-in can fill a missing page from the last scan, but a stale
        // snapshot must not undo changes already pushed after that scan.
        if self.progress.revision.is_empty() {
            folder.flags.clear();
            folder.removed.clear();
        }
        if crate::web::writer() && (!folder.flags.is_empty() || !folder.removed.is_empty() || !folder.new.is_empty()) {
            let sync = SyncResult { account, email: req.account.email, folders: vec![folder], ..Default::default() };
            mailcraft_engine::cmd::account::apply_sync(&mut app.session, sync).map_err(|_| INVALID)?;
        }
        if let Some(window) = reply.lists
            && let Some(inbox) = app.session.mailbox.folder_of_kind(account, FolderKind::Inbox)
        {
            let lists = mailcraft_engine::list::RelayLists::resolve(&app.session, inbox, crate::web::page_number(), &window).ok_or(INVALID)?;
            app.session.set_relay_lists(lists);
            if !self.restored_list {
                self.restored_list = true;
                if let Some(mode) = crate::web::requested_list() {
                    let _ = app.execute("folder.select", json!({"id":inbox}));
                    app.session.view.filter = if mode == "unread" { mailcraft_engine::Filter::Unread } else { mailcraft_engine::Filter::All };
                    app.session.view.all_mail = mode == "all";
                    app.session.sel.messages.clear();
                }
            }
        }
        self.seen = (!reply.more || !crate::web::writer()).then(|| self.progress.revision.clone());
        Ok(())
    }
    pub fn tick(&mut self, app: &mut MailApp, id: Id, ctx: &egui::Context) {
        let now = js_sys::Date::now();
        let owner = (app.session.openings(), id);
        if self.owner != Some(owner) {
            *self = Self { owner: Some(owner), ..Default::default() };
        }
        if app.offline() {
            self.feed = None;
            self.pending = None;
            self.check = None;
            self.reconnect = 0.;
            return;
        }
        if crate::screen_lock::take_refresh() {
            // Discard pre-sleep replies and subscribe to the latest committed snapshot.
            self.feed = None;
            self.pending = None;
            self.check = None;
            self.reconnect = 0.;
            self.delay = 0.;
            self.progress = Status::default();
            self.force_refresh();
        }
        self.events(ctx, now);
        if let Some(answer) = self.check.as_ref().map(|c| c.rx.try_recv())
            && !matches!(answer, Err(mpsc::TryRecvError::Empty))
            && let Some(check) = self.check.take()
        {
            self.comparison_failed = match answer {
                Ok(Ok(Some(reply))) => self.reconcile(app, check, reply).is_err(),
                Ok(Ok(None)) => {
                    self.seen = Some(self.progress.revision.clone());
                    false
                }
                _ => true,
            };
            if self.comparison_failed {
                self.comparison_due = now + 5000.;
            }
        }
        if self.seen.as_ref() != Some(&self.progress.revision) && !self.reset && self.check.is_none() {
            ctx.request_repaint_after(std::time::Duration::from_secs(1));
            if now < self.comparison_due {
                return;
            }
            let mb = &app.session.mailbox;
            if !app.syncing()
                && self.check.is_none()
                && crate::storage::status() == "Synced"
                && self.seen.as_ref() != Some(&self.progress.revision)
                && (self.progress.state == "Paused" || !self.progress.revision.is_empty())
                && let Some(f) = mb.folder_of_kind(id, FolderKind::Inbox).and_then(|key| mb.folder(key))
                && f.uid_validity != 0
                && let Some(account) = mb.account(id)
            {
                let epoch = f.uid_validity;
                if self.progress.validity != 0 && self.progress.validity != epoch {
                    self.reset = true;
                    return;
                }
                let mut requested: Vec<_> = mb.messages_in(f.id).map(|m| m.uid).filter(|uid| *uid != 0).collect();
                requested.sort_unstable();
                requested.dedup();
                if requested.len() > 1536 {
                    self.comparison_failed = true;
                    return;
                }
                let body = json!({"Email":account.email,"Validity":epoch,"Page":crate::web::page_number(),"KnownUIDs":requested,"Lists":true});
                let (tx, rx) = mpsc::channel();
                self.check = Some(Check { owner, epoch, requested, rx });
                let ctx = ctx.clone();
                spawn_local(async move {
                    let result = request("/store/gmail-reconcile", Some(body), Arc::default(), 9 << 20)
                        .await
                        .and_then(|b| if b.is_empty() { Ok(None) } else { serde_json::from_slice(&b).map(Some).map_err(|_| INVALID) });
                    let _ = tx.send(result);
                    ctx.request_repaint();
                });
            }
        }
    }
    pub fn publish(&self, ctx: &egui::Context, ready: bool, session: &mailcraft_engine::Session) -> String {
        let page = crate::web::page_number();
        let (suffix, total) = match session.relay_lists() {
            Some(l) if session.all_mail() => ("&list=all", l.all_total),
            Some(l) if session.view.filter == mailcraft_engine::Filter::Unread => ("&list=unread", l.unread_total),
            Some(l) if session.view.filter == mailcraft_engine::Filter::All => ("", l.inbox_total),
            _ => ("", self.progress.total.max(crate::storage::total())),
        };
        let pages = total.div_ceil(200).max(1);
        let clean = ready && crate::web::clean();
        ctx.data_mut(|d| d.insert_temp(egui::Id::unique("inbox-pages"), (page, pages, clean)));
        if let Some(to) = ctx.data_mut(|d| d.remove_temp::<usize>(egui::Id::unique("inbox-to")))
            && clean
            && (to < pages || to == 0)
            && let Some(w) = web_sys::window()
        {
            let _ = w.location().set_search(&format!("?inbox={to}{suffix}"));
        }
        if self.reset {
            return "Gmail Inbox renumbered · sync paused".into();
        }
        if self.comparison_failed {
            return "Gmail refresh pending".into();
        }
        let p = &self.progress;
        let large = if p.large > 0 { format!(" · {} too large", p.large) } else { String::new() };
        let label = match p.state.as_str() {
            "" => "Gmail · Checking status".to_owned(),
            "Paused" => "Gmail paused · Use Sync Inbox".to_owned(),
            "Connecting" => "Connecting to Gmail…".to_owned(),
            "Indexing" => format!("Indexing Gmail · {} / {}", p.headers, p.total),
            "Syncing" => format!("Syncing Gmail · {} / {}{large}", p.stored, p.total),
            "Up to date" => format!("Gmail up to date · {} / {}{large}", p.stored, p.total),
            "Retrying" => "Gmail · Waiting to retry".to_owned(),
            _ => format!("Gmail · {}", p.state),
        };
        if !self.feed.as_ref().is_some_and(|f| f.ready) && !p.state.is_empty() { format!("{label} · reconnecting") } else { label }
    }
}
