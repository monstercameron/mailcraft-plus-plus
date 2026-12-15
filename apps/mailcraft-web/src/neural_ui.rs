// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! MailCraft owns classification, selection, rule order and mutations.
use crate::history_plan;
use crate::mirror::{self, request};
use crate::neural::{self, Label};
use crate::spam;
use mailcraft_engine::cmd::account::{apply_sync, sync_request};
use mailcraft_model::neural_history::PAUSE_DELAY;
use mailcraft_model::neural_queue::{PARALLEL, Queue, Retry};
use mailcraft_model::sync::SyncResult;
use mailcraft_model::{FolderKind, Id, Message, Rgb};
use mailcraft_ui_egui::MailApp;
use serde_json::json;
use std::collections::{HashMap, HashSet};
use std::{
    collections::VecDeque,
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
        mpsc,
    },
};
#[path = "learned_filing.rs"]
mod filing;
#[path = "neural_history.rs"]
mod history;
#[path = "identity.rs"]
mod identity;
#[path = "neural_rescan.rs"]
mod rescan;
type Result<T> = std::result::Result<T, String>;
#[derive(Clone, Copy, PartialEq, Eq)]
enum JobKind {
    Incoming,
    Manual,
    History,
}
enum Screening {
    Scored(Option<f64>),
    Review(serde_json::Value),
    Reviewed(spam::Verdict),
}
// Only normalized terms travel through the optional junk review. A skipped,
// protected or code-bearing message has no evidence and cannot be promoted.
type Decision = (Vec<f64>, Screening, Option<Vec<String>>);
const MAX_REVIEWS: usize = 2;
struct Scan {
    opening: u64,
    scope: (Id, u32, u32),
    after: u32,
    rx: mpsc::Receiver<Result<mirror::Index>>,
}
struct Job {
    learned: Option<neural::Destination>,
    rescan: Option<rescan::Check>,
    id: Id,
    account: Id,
    epoch: u32,
    uid: u32,
    opening: u64,
    identity: String,
    labels: Vec<Label>,
    kind: JobKind,
    stop: Arc<AtomicBool>,
    downloading: Arc<AtomicBool>,
    reviewing: bool,
    waiting: Option<Decision>,
    rx: mpsc::Receiver<Result<Decision>>,
}
#[derive(Default)]
pub struct Filter {
    filing: filing::Filing,
    rescan: rescan::Worker,
    identities: identity::Scanner,
    history: history::HistoryController,
    history_active: bool,
    history_progress: Option<(u32, u32)>,
    history_reopened: Option<u64>,
    exclusion: String,
    exclusion_note: &'static str,
    wizard: Option<crate::category_wizard::Wizard>,
    pub open: bool,
    editor: Option<CategoryEditor>,
    active: Vec<Job>,
    scan: Option<Scan>,
    scan_retry: Retry,
    caught_up: bool,
    manual_wait: HashMap<Id, Retry>,
    waiting: usize,
    retry_in: u64,
    background_checked: usize,
    junk: usize,
    reviewed: usize,
    confirmed: usize,
    held: usize,

    queue: VecDeque<Id>,
    notice: String,
    ran: usize,
    requested: usize,
    filed: usize,
    processed: std::collections::HashSet<Id>,
    counts: Vec<(usize, usize)>,
    counted_at: Option<(Id, u64, u64)>,
}
#[derive(Default)]
struct CategoryEditor {
    label: Option<Label>,
    name: String,
    description: String,
    include: String,
    exclude: String,
    folder: Option<Id>,
    error: String,
}
impl CategoryEditor {
    fn edit(l: &Label) -> Self {
        Self {
            label: Some(l.clone()),
            name: l.name.clone(),
            description: l.hint.clone(),
            include: l.include.clone(),
            exclude: l.exclude.clone(),
            folder: Some(l.folder),
            error: String::new(),
        }
    }
    fn save(&self, app: &mut MailApp, account: Id) -> Result<()> {
        let target = if let Some(ref l) = self.label {
            l.clone()
        } else {
            let same = |l: &Label| mailcraft_model::sync::same_category(&l.name, self.name.trim());
            if neural::labels(&app.session.mailbox, account).iter().any(same) {
                return Err("That category already has a rule. Use Edit to refine it.".into());
            }
            let hint = self.description.chars().take(100).collect::<String>();
            neural::add(&mut app.session, account, &self.name, &hint, "#2F6FD0", self.folder)?;
            neural::labels(&app.session.mailbox, account).into_iter().find(same).ok_or("Could not find the new category.")?
        };
        neural::refine(&mut app.session, account, &target, &self.description, &self.include, &self.exclude)
    }
    fn show(&mut self, app: &mut MailApp, account: Id, ui: &mut egui::Ui, ready: bool) -> Option<bool> {
        ui.spacing_mut().item_spacing.y = 8.;
        if self.label.is_some() {
            ui.heading(format!("Refine {}", self.name));
            if let Some(folder) = self.folder {
                ui.weak(format!("Move to  ›  {}", app.session.mailbox.folder_path(folder)));
            }
        } else {
            ui.heading("New category");
            ui.horizontal(|ui| {
                ui.add(egui::TextEdit::singleline(&mut self.name).hint_text("Category name").desired_width(225.).char_limit(48));
                let mb = &app.session.mailbox;
                let caption = self.folder.and_then(|id| mb.folder(id)).map_or("Matching folder", |f| &f.name);
                egui::ComboBox::from_id_salt("neural-folder").selected_text(caption).width(200.).show_ui(ui, |ui| {
                    ui.selectable_value(&mut self.folder, None, "Matching folder");
                    for f in mb.folders.iter().filter(|f| neural::safe_folder(mb, account, f.id)) {
                        ui.selectable_value(&mut self.folder, Some(f.id), mb.folder_path(f.id));
                    }
                });
            });
            ui.weak("A matching folder uses the category name. MailCraft creates it if needed.");
        }
        ui.separator();
        for (title, field, example) in [
            ("What belongs here", &mut self.description, "Travel bookings and changes to confirmed trips"),
            ("Include", &mut self.include, "Flight confirmations, hotel reservations, train tickets"),
            ("Exclude", &mut self.exclude, "Fare alerts, travel deals and loyalty offers"),
        ] {
            ui.strong(title);
            ui.add(egui::TextEdit::multiline(field).desired_width(f32::INFINITY).desired_rows(2).char_limit(240).hint_text(example));
        }
        ui.weak("Use general examples without private information. Updated guidance applies on the next run. Use Find missed mail to preview Inbox matches.");
        if !self.error.is_empty() {
            ui.label(&self.error);
        }
        let mut done = None;
        ui.horizontal(|ui| {
            let caption = if self.label.is_some() { "Save changes" } else { "Create category" };
            if mailcraft_ui_egui::widgets::primary_button(ui, caption, ready && !self.name.trim().is_empty()).clicked() {
                match self.save(app, account) {
                    Ok(()) => done = Some(true),
                    Err(e) => self.error = e,
                }
            }
            if ui.button("Cancel").clicked() {
                done = Some(false)
            }
        });
        done
    }
}

fn importance_terms(m: &Message, learn: bool) -> Option<Vec<String>> {
    if !learn {
        return None;
    }
    let shown = m.shown_text();
    let sample = shown.chars().take(2400).collect::<String>();
    crate::learned_importance::incoming_terms(&m.subject, &sample)
}
fn text(m: &Message) -> String {
    m.shown_text().split_whitespace().take(500).collect::<Vec<_>>().join(" ").chars().take(2400).collect()
}
impl Filter {
    pub fn wake_arrivals(&mut self) {
        self.caught_up = false;
        if self.scan_retry.delay == 0 {
            self.scan_retry.due = 0;
        }
    }
    pub fn activity(&self, rows: &mut mailcraft_ui_egui::message_activity::MessageActivity) {
        self.identities.activity(rows);
        for job in &self.active {
            if job.waiting.is_none() {
                rows.report(job.id, if job.reviewing { "Luna is reviewing possible junk" } else { "Jev is checking this message" });
            }
        }
    }
    pub fn running(&self) -> bool {
        !self.active.is_empty() || !self.queue.is_empty() || self.history_active
    }
    fn enqueue(&mut self, ids: Vec<Id>, ctx: &egui::Context) {
        self.ran = 0;
        self.filed = 0;
        self.requested = ids.len();
        self.queue = ids.into();
        self.notice.clear();
        ctx.request_repaint();
    }
    pub fn status(&self, auto: bool) -> String {
        let reviewing = self.active.iter().filter(|job| job.reviewing).count();
        if reviewing > 0 {
            return format!("Luna · {reviewing} reviewing");
        }
        if !self.active.is_empty() || !self.queue.is_empty() {
            if self.requested > self.ran && (!self.queue.is_empty() || self.active.iter().any(|j| j.kind == JobKind::Manual)) {
                format!("Jev  {} / {}", self.ran, self.requested)
            } else if let Some((done, total)) = self.history_progress
                && self.history_active
            {
                format!("Jev history  {} / {}", done, total.max(done))
            } else {
                format!("Jev · {} active", self.active.len())
            }
        } else if let Some((done, total)) = self.history_progress
            && self.history_active
        {
            format!("Jev history  {} / {}", done, total.max(done))
        } else if self.waiting > 0 {
            format!("Jev · {} waiting", self.waiting)
        } else if auto {
            "Jev watching".into()
        } else {
            "Jev idle".into()
        }
    }
    fn cancel_kind(&mut self, kind: JobKind) {
        self.active.retain(|job| {
            if job.kind != kind {
                return true;
            }
            job.stop.store(true, Ordering::Relaxed);
            false
        });
        match kind {
            JobKind::Incoming => {
                self.scan = None;
                self.caught_up = false;
                self.scan_retry = Retry::default();
                self.waiting = 0;
            }
            JobKind::Manual => {
                self.queue.clear();
                self.manual_wait.clear();
            }
            JobKind::History => {
                self.history.clear_inflight();
            }
        }
    }
    fn exclusions(&mut self, app: &mut MailApp, ui: &mut egui::Ui) {
        let count = app.ui.never_scan.addresses().len();
        egui::CollapsingHeader::new(format!("Never scan ({count})")).id_salt("never-scan-addresses").show(ui, |ui| {
            ui.weak("Skip mail from or to these addresses in AI tools, category suggestions, date and code detection. This cannot recall earlier requests.");
            ui.add_enabled_ui(crate::web::writer(),|ui|{
                let mut add=false;
                ui.horizontal_wrapped(|ui|{
                    let response=ui.add(egui::TextEdit::singleline(&mut self.exclusion).hint_text("name@example.org").char_limit(320).desired_width(230.));
                    add=(response.lost_focus() && ui.input(|i|i.key_pressed(egui::Key::Enter))) || ui.button("Add").clicked();
                    if let Some(m)=app.session.reading_message()
                        && !m.from.email.is_empty()
                        && ui.button("Use sender").clicked(){
                        self.exclusion=m.from.email.clone();
                        self.exclusion_note="";
                    }
                });
                if add {
                    match app.ui.never_scan.add(&self.exclusion){
                        Ok(())=>{
                            self.exclusion.clear();
                            self.exclusion_note="Address excluded.";
                            for job in &self.active {
                                if app.session.mailbox.message(job.id).is_some_and(|m|app.ui.scan_excluded(m)){
                                    job.stop.store(true,Ordering::Relaxed);
                                }
                            }
                            ui.ctx().request_repaint();
                        }
                        Err(e)=>self.exclusion_note=e,
                    }
                }
                if !self.exclusion_note.is_empty(){ui.weak(self.exclusion_note);}
                let mut remove=None;
                egui::ScrollArea::vertical().id_salt("never-scan-list").max_height(108.).show(ui,|ui|{
                    for address in app.ui.never_scan.addresses(){
                        ui.horizontal(|ui|{
                            if ui.small_button("Remove").clicked(){remove=Some(address.to_owned());}
                            ui.add(egui::Label::new(address).truncate()).on_hover_text(address);
                        });
                    }
                });
                if let Some(address)=remove {
                    app.ui.never_scan.remove(&address);
                    self.exclusion_note="Removed. Future scans can include this address.";
                    ui.ctx().request_repaint();
                }
            });
        });
    }

    fn begin(&mut self, app: &MailApp, account: Id, id: Id, kind: JobKind, ctx: &egui::Context) -> Result<()> {
        self.begin_check(app, account, id, kind, ctx, None)
    }
    fn begin_check(&mut self, app: &MailApp, account: Id, id: Id, kind: JobKind, ctx: &egui::Context, rescan: Option<rescan::Check>) -> Result<()> {
        let rechecking = rescan.is_some();
        let mb = &app.session.mailbox;
        let m = mb
            .message(id)
            .filter(|m| {
                m.account == account && !m.draft && (rechecking || (Some(m.folder) == mb.folder_of_kind(account, FolderKind::Inbox) && m.uid != 0))
            })
            .ok_or("Select a received Inbox message.")?;
        if app.ui.scan_excluded(m) {
            return Err("Skipped an excluded address.".into());
        }
        let excluded = app.ui.never_scan.clone();
        let (epoch, uid) = if rechecking {
            let source = mb.imap_key(m).filter(|k| k.remote.eq_ignore_ascii_case("INBOX")).ok_or("Source changed")?;
            (source.uid_validity, source.uid)
        } else {
            (mb.folder(m.folder).ok_or("Inbox unavailable")?.uid_validity, m.uid)
        };
        let labels = neural::labels(mb, account);
        let learned = if rechecking { None } else { self.filing.route(m, epoch) };
        let planned = learned.as_ref().map(|target| target.scores(&labels));
        let check_spam = !rechecking && app.ui.neural_spam && spam::eligible(mb, account, id);
        let second_pass = app.ui.neural_luna_review && check_spam;
        if labels.is_empty() && !app.ui.neural_spam {
            return Err("Add a label and destination first.".into());
        }
        let (tx, rx) = mpsc::channel();
        let id = m.id;
        let key = app.session.mailbox.account(account).ok_or("Account unavailable")?.email.clone();
        let subject = m.subject.chars().take(350).collect::<String>();
        let sender = crate::ai_privacy::sender_domain(&m.from.email);
        let role = crate::ai_privacy::sender_role(&m.from.email);
        let private = !crate::list_summaries::allowed(m);
        let learn = kind == JobKind::Incoming
            && mb
                .learned_importance
                .rules
                .iter()
                .any(|r| r.account == account && r.epoch == epoch && uid > r.after && r.sender.eq_ignore_ascii_case(m.from.email.trim()));
        let excerpt = (!m.unfetched && !private).then(|| (text(m), importance_terms(m, learn)));
        let identity = m.message_id.clone();
        let stop = Arc::new(AtomicBool::new(false));
        let downloading = Arc::new(AtomicBool::new(m.unfetched));
        self.active.push(Job {
            learned,
            rescan,
            reviewing: false,
            waiting: None,
            downloading: downloading.clone(),
            id,
            account,
            epoch,
            uid,
            opening: app.session.openings(),
            identity: identity.clone(),
            labels: labels.clone(),
            kind,
            stop: stop.clone(),
            rx,
        });
        let ctx = ctx.clone();
        wasm_bindgen_futures::spawn_local(async move {
            let answer: Result<Decision> = async {
                if private {
                    return Ok((if rechecking { Vec::new() } else { vec![0.0; labels.len()] }, Screening::Scored(None), None));
                }
                // With only spam screening enabled, protected senders need no model call or retry.
                if labels.is_empty() && !check_spam {
                    return Ok((Vec::new(), Screening::Scored(None), None));
                }
                let (body, words) = match excerpt {
                    Some(b) => b,
                    None => {
                        let data = json!({"Email":key,"Validity":epoch,"UID":uid});
                        match request("/store/gmail-message", Some(data), stop.clone(), 8 << 20).await {
                            Ok(mime) => {
                                let msg = mailcraft_mime_model::parse(&mime);
                                if msg.message_id != identity {
                                    return Err("Message changed. Sync first.".into());
                                }
                                if excluded.matches(&msg) || !crate::list_summaries::allowed(&msg) {
                                    return Ok((if rechecking { Vec::new() } else { vec![0.0; labels.len()] }, Screening::Scored(None), None));
                                }
                                (text(&msg), importance_terms(&msg, learn))
                            }
                            // An oversized attachment never blocks a header-only decision.
                            Err(mirror::TOO_LARGE) if rechecking => return Ok((Vec::new(), Screening::Scored(None), None)),
                            Err(mirror::TOO_LARGE) => (String::new(), None),
                            Err(e) => return Err(e.into()),
                        }
                    }
                };
                downloading.store(false, Ordering::Relaxed);
                ctx.request_repaint();
                if mailcraft_ui_egui::reading::contains_message_code(&subject, &body) {
                    return Ok((if rechecking { Vec::new() } else { vec![0.0; labels.len()] }, Screening::Scored(None), None));
                }
                // The same minimized state is used for both Jev and optional second opinions.
                let state = json!({
                    "sender":sender,
                    "sender_role":role,
                    "subject":crate::ai_privacy::minimize(&subject),
                    "excerpt":crate::ai_privacy::minimize(&body),
                });
                let ask_labels = planned.is_none();
                let mut scores = planned.unwrap_or_default();
                let mut spam_score = None;
                let mut chunks = if ask_labels { labels.as_slice() } else { &[] }.chunks(15);
                loop {
                    let batch = chunks.next().unwrap_or_default();
                    let ask_spam = check_spam && spam_score.is_none();
                    if batch.is_empty() && !ask_spam {
                        break;
                    }
                    if stop.load(Ordering::Relaxed) {
                        return Err("Stopped".into());
                    }
                    let mut data = neural::questions(&state, batch);
                    if ask_spam {
                        data["questions"]["spam"] = spam::question();
                    }
                    let raw = request("/tunnel/jev", Some(data), stop.clone(), 1 << 20).await?;
                    if ask_spam {
                        spam_score = Some(spam::score(&raw)?);
                        let mut reply: serde_json::Value = serde_json::from_slice(&raw).map_err(|_| "Invalid Jev answer")?;
                        reply["answers"].as_object_mut().ok_or("Missing answers")?.remove("spam");
                        scores.extend(neural::scores(&serde_json::to_vec(&reply).map_err(|_| "Invalid Jev answer")?, batch.len())?);
                    } else {
                        scores.extend(neural::scores(&raw, batch.len())?);
                    }
                }
                let screening = if spam::needs_review(spam_score, second_pass) { Screening::Review(state) } else { Screening::Scored(spam_score) };
                Ok((scores, screening, words))
            }
            .await;
            let _ = tx.send(answer);
            ctx.request_repaint();
        });
        Ok(())
    }
    fn scan_arrivals(&mut self, app: &mut MailApp, account: Id, ctx: &egui::Context, now: u64) {
        let Some(scope) = app.ui.neural_after else { return };
        let mb = &app.session.mailbox;
        let Some(f) = mb.folder_of_kind(account, FolderKind::Inbox).and_then(|id| mb.folder(id)) else { return };
        if scope.0 != account || scope.1 != f.uid_validity || scope.1 == 0 {
            self.cancel_kind(JobKind::Incoming);
            self.notice = "Inbox identity changed. Enable the filter again after sync.".into();
            app.ui.neural_after = None;
            return;
        }
        if mb.neural_queue.as_ref().is_none_or(|q| q.scope() != scope) {
            self.cancel_kind(JobKind::Incoming);
            app.session.mailbox.neural_queue = Some(Queue::new(scope));
            app.session.mailbox_changed();
        }
        if let Some(scan) = &self.scan {
            let answer = match scan.rx.try_recv() {
                Ok(v) => v,
                Err(mpsc::TryRecvError::Empty) => return,
                Err(_) => Err("Inbox scan interrupted".into()),
            };
            let Some(scan) = self.scan.take() else { return };
            if scan.opening != app.session.openings()
                || scan.scope != scope
                || app.session.mailbox.neural_queue.as_ref().is_none_or(|q| q.through != scan.after)
            {
                self.caught_up = false;
                return;
            }
            match answer.and_then(|index| Self::accept_page(app, account, index)) {
                Ok(count) => {
                    // A concurrent push may have cleared caught_up while this page was loading.
                    self.caught_up &= count == 0;
                    self.scan_retry = Retry::default();
                }
                Err(e) => {
                    self.caught_up = false;
                    self.scan_retry.fail(now);
                    self.notice = e;
                }
            }
        }
        if self.caught_up || now < self.scan_retry.due || app.offline() || app.syncing() || crate::storage::pending() {
            return;
        }
        let mb = &app.session.mailbox;
        let Some(q) = &mb.neural_queue else { return };
        let room = q.room();
        if room == 0 || q.pending.len() >= 32 && q.pending.values().any(|r| r.due == 0) {
            return;
        }
        let Some(email) = mb.account(account).map(|a| a.email.clone()) else { return };
        let after = q.through;
        let (tx, rx) = mpsc::channel();
        self.caught_up = true;
        self.scan = Some(Scan { opening: app.session.openings(), scope, after, rx });
        let ctx = ctx.clone();
        wasm_bindgen_futures::spawn_local(async move {
            let result = mirror::arrivals(&email, scope.1, after, room).await.map_err(str::to_owned);
            let _ = tx.send(result);
            ctx.request_repaint();
        });
    }
    fn accept_page(app: &mut MailApp, account: Id, index: mirror::Index) -> Result<usize> {
        if index.rows.is_empty() {
            return Ok(0);
        }
        let uids: Vec<_> = index.rows.iter().map(|row| row.uid).collect();
        let req = sync_request(&app.session, account).map_err(|_| "Inbox unavailable")?;
        let delta = mirror::delta(&req, index, false)?;
        if !delta.new.is_empty() {
            let sync = SyncResult { account, email: req.account.email, folders: vec![delta], ..Default::default() };
            apply_sync(&mut app.session, sync).map_err(|_| "Could not receive the new mail")?;
        }
        let mb = &app.session.mailbox;
        let inbox = mb.folder_of_kind(account, FolderKind::Inbox).ok_or("Inbox unavailable")?;
        let available: HashSet<_> = mb.messages_in(inbox).filter(|m| !m.draft).map(|m| m.uid).collect();
        let Some(q) = app.session.mailbox.neural_queue.as_mut() else { return Err("Filter stopped".into()) };
        for &uid in &uids {
            q.observe(uid, available.contains(&uid));
        }
        app.session.mailbox_changed();
        Ok(uids.len())
    }
    fn collect(&mut self, app: &mut MailApp, account: Id, now: u64, ctx: &egui::Context) {
        let mut pause_history = false;
        for index in (0..self.active.len()).rev() {
            let Some(active) = self.active.get_mut(index) else { continue };
            let answer = if let Some(ready) = active.waiting.take() {
                Ok(ready)
            } else {
                match active.rx.try_recv() {
                    Ok(r) => r,
                    Err(mpsc::TryRecvError::Empty) => continue,
                    Err(_) => Err("Classification interrupted".into()),
                }
            };
            let mut job = self.active.swap_remove(index);
            let mb = &app.session.mailbox;
            if job.account != account || job.opening != app.session.openings() {
                continue;
            }
            if let Some(check) = &job.rescan {
                self.collect_rescan(app, &job, check, answer);
                continue;
            }
            let current = mb.message(job.id).is_some_and(|m| {
                !app.ui.scan_excluded(m)
                    && m.account == account
                    && m.message_id == job.identity
                    && m.uid == job.uid
                    && !m.draft
                    && mb.folder(m.folder).is_some_and(|f| f.kind == FolderKind::Inbox && f.uid_validity == job.epoch)
            });
            if !current {
                let mut changed = false;
                if let Some(q) = app.session.mailbox.neural_queue.as_mut()
                    && q.epoch == job.epoch
                    && q.finish(job.uid)
                {
                    changed = true;
                }
                if let Some(h) = app.session.mailbox.neural_history.as_mut()
                    && h.epoch == job.epoch
                    && h.record_skip(job.uid)
                {
                    changed = true;
                }
                if changed {
                    app.session.mailbox_changed();
                }
                self.notice = "Skipped an item that changed while filtering.".into();
                continue;
            }
            // Recheck eligibility before sharing any excerpt with a second provider.
            // Each job stays in the same slot and keeps its original Jev category scores.
            let can_review = app.ui.neural_spam
                && app.ui.neural_luna_review
                && spam::eligible(mb, account, job.id)
                && mb.message(job.id).is_some_and(crate::list_summaries::allowed);
            let answer = match answer {
                Ok((scores, Screening::Review(state), words)) if can_review && !app.offline() && crate::web::writer() => {
                    if self.active.iter().filter(|j| j.reviewing).count() >= MAX_REVIEWS {
                        job.waiting = Some((scores, Screening::Review(state), words));
                        self.active.push(job);
                        continue;
                    }
                    let (tx, rx) = mpsc::channel();
                    job.rx = rx;
                    job.reviewing = true;
                    let stop = job.stop.clone();
                    let wake = ctx.clone();
                    self.active.push(job);
                    wasm_bindgen_futures::spawn_local(async move {
                        let reply = crate::assistant::review_junk(&wake, spam::prompt(&state), stop).await;
                        let verdict = spam::verdict(reply.as_deref().map_err(|e| *e));
                        let _ = tx.send(Ok((scores, Screening::Reviewed(verdict), words)));
                        wake.request_repaint();
                    });
                    continue;
                }
                other => other,
            };
            let cleared = matches!(&answer, Ok((_, Screening::Scored(Some(score)),_)) if *score < spam::REVIEW_FROM)
                || matches!(&answer, Ok((_, Screening::Reviewed(spam::Verdict::Legitimate), _))) && can_review;
            let mut evidence = None;
            let result = answer.and_then(|(scores, screening, words)| {
                if matches!(screening, Screening::Review(_)) || (job.reviewing && !can_review) {
                    return Ok("Review stopped. Left in Inbox.".to_string());
                }
                if let Screening::Reviewed(verdict) = screening {
                    self.reviewed += 1;
                    match verdict {
                        spam::Verdict::Junk => {
                            if spam::move_to_junk(&mut app.session, account, job.id)? {
                                self.junk += 1;
                                self.confirmed += 1;
                                return Ok("Luna confirmed junk → Junk E-mail".into());
                            }
                            return Ok("Message changed. Left in Inbox.".into());
                        }
                        spam::Verdict::Legitimate => {}
                        spam::Verdict::Unsure | spam::Verdict::Unavailable => {
                            self.held += 1;
                            return Ok(if verdict == spam::Verdict::Unsure {
                                "Luna was unsure. Left in Inbox."
                            } else {
                                "Luna review unavailable. Left in Inbox."
                            }
                            .into());
                        }
                    }
                }
                if job.labels != neural::labels(&app.session.mailbox, account) {
                    return Err("Filing rules changed".into());
                }
                if app.ui.neural_spam
                    && let Screening::Scored(Some(score)) = screening
                    && spam::apply(&mut app.session, account, job.id, score)?
                {
                    self.junk += 1;
                    return Ok("Likely spam → Junk Email".to_string());
                }
                if !app.ui.neural_spam || cleared {
                    evidence = words;
                }
                if app.session.mailbox.message(job.id).and_then(|m| self.filing.route(m, job.epoch)) != job.learned {
                    return Err("Filing decision changed".into());
                }
                neural::apply(&mut app.session, account, job.id, &job.labels, &scores)
            });
            match result {
                Ok(summary) => {
                    if cleared && job.kind == JobKind::Incoming {
                        self.identities.consider(app, &job);
                    }
                    self.processed.insert(job.id);
                    self.manual_wait.remove(&job.id);
                    let mut changed = false;
                    if let Some(q) = app.session.mailbox.neural_queue.as_mut()
                        && q.epoch == job.epoch
                        && q.finish(job.uid)
                    {
                        changed = true;
                    }
                    let moved_to_junk = app
                        .session
                        .mailbox
                        .message(job.id)
                        .is_some_and(|m| Some(m.folder) == app.session.mailbox.folder_of_kind(account, FolderKind::Junk));
                    // Match after junk review, preserving the original UID even when filed.
                    if job.kind == JobKind::Incoming
                        && !moved_to_junk
                        && let Some(words) = evidence
                        && crate::learned_importance::apply_arrival(app, job.id, job.epoch, job.uid, Some(&words))
                    {
                        changed = true;
                    }
                    let moved_out = app
                        .session
                        .mailbox
                        .message(job.id)
                        .is_some_and(|m| Some(m.folder) != app.session.mailbox.folder_of_kind(account, FolderKind::Inbox));
                    if let Some(h) = app.session.mailbox.neural_history.as_mut()
                        && h.epoch == job.epoch
                        && h.record_outcome(job.uid, moved_out, moved_to_junk)
                    {
                        changed = true;
                    }
                    if changed {
                        app.session.mailbox_changed();
                    }
                    match job.kind {
                        JobKind::Incoming => self.background_checked += 1,
                        JobKind::Manual => {
                            self.ran += 1;
                            if moved_out {
                                self.filed += 1;
                            }
                        }
                        JobKind::History => {}
                    }
                    self.notice = summary;
                }
                Err(reason) => {
                    self.notice = reason.clone();
                    match job.kind {
                        JobKind::Incoming => {
                            if let Some(q) = app.session.mailbox.neural_queue.as_mut() {
                                q.retry(job.uid, now);
                                app.session.mailbox_changed();
                            }
                        }
                        JobKind::Manual => {
                            self.manual_wait.entry(job.id).or_default().fail(now);
                            self.queue.push_back(job.id);
                        }
                        JobKind::History => {
                            if let Some(h) = app.session.mailbox.neural_history.as_mut()
                                && h.epoch == job.epoch
                            {
                                if history_plan::is_reconnect_error(&reason) {
                                    h.reset_retry(job.uid);
                                    h.pause("Gmail is paused and an older message body is not cached yet. Use Sync Inbox, then Resume.");
                                    pause_history = true;
                                } else if h.retry(job.uid, now).is_some_and(|d| d >= PAUSE_DELAY) {
                                    h.pause(format!("Paused after repeated errors: {reason}"));
                                    pause_history = true;
                                }
                                app.session.mailbox_changed();
                            }
                        }
                    }
                }
            }
        }
        if pause_history {
            self.cancel_kind(JobKind::History);
        }
    }
    // Keep at most three MIME downloads in memory while up to ten small
    // classification requests run. A retry deadline holds neither slot.
    fn loading_limit(&self) -> bool {
        self.active.iter().filter(|j| j.downloading.load(Ordering::Relaxed)).count() >= 3
    }
    fn sync_history_status(&mut self, app: &MailApp) {
        let hist_running = app.session.mailbox.neural_history.as_ref().is_some_and(|h| h.is_running());
        self.history_active = hist_running || self.active.iter().any(|j| j.kind == JobKind::History);
        self.history_progress =
            app.session.mailbox.neural_history.as_ref().filter(|h| h.is_running()).map(|h| (h.processed_count(), h.total.max(h.processed_count())));
    }
    fn drive(&mut self, app: &mut MailApp, account: Id, ctx: &egui::Context) {
        self.identities.drive(app, account, ctx);
        if !crate::web::writer() {
            if self.running() {
                self.cancel_kind(JobKind::Incoming);
                self.cancel_kind(JobKind::Manual);
                self.cancel_kind(JobKind::History);
            }
            self.history_active = false;
            self.history_progress = None;
            return;
        }
        let now = js_sys::Date::now() as u64;
        self.read_rescan(app);
        self.collect(app, account, now, ctx);
        let active_history_jobs = self.active.iter().any(|j| j.kind == JobKind::History);
        self.history.maybe_complete(app, active_history_jobs, &mut self.notice);
        let hist_running = match self.history.preflight(app, account, now) {
            Ok(active) => active,
            Err(msg) => {
                self.cancel_kind(JobKind::History);
                self.notice = msg;
                false
            }
        };
        if hist_running {
            let active_jobs = !self.active.is_empty() || !self.queue.is_empty() || self.scan.is_some();
            let subview = self.editor.is_some() || self.wizard.is_some();
            self.history.maybe_navigate(app, now, active_jobs, subview, self.open, &mut self.notice);
        }
        self.sync_history_status(app);
        if app.offline() || crate::storage::status() != "Synced" {
            return;
        }
        if app.ui.neural_after.is_some() {
            self.scan_arrivals(app, account, ctx, now);
            if !self.caught_up || app.session.mailbox.neural_queue.as_ref().is_some_and(|q| !q.pending.is_empty()) {
                ctx.request_repaint_after(std::time::Duration::from_secs(1));
            }
        }
        let mut running: HashSet<_> = self.active.iter().map(|job| job.uid).collect();
        let mut incoming_blocked = false;
        if let Some(scope) = app.ui.neural_after
            && let Some(q) = &app.session.mailbox.neural_queue
            && q.scope() == scope
        {
            let due = q.due(now, &running);
            let mb = &app.session.mailbox;
            let Some(inbox) = mb.folder_of_kind(account, FolderKind::Inbox) else { return };
            let ids: HashMap<_, _> = mb.messages_in(inbox).filter(|m| !m.draft).map(|m| (m.uid, m.id)).collect();
            for uid in due {
                if self.loading_limit() {
                    incoming_blocked = true;
                    break;
                }
                let Some(id) = ids
                    .get(&uid)
                    .copied()
                    .filter(|id| !self.processed.contains(id) && app.session.mailbox.message(*id).is_some_and(|m| !app.ui.scan_excluded(m)))
                else {
                    if let Some(q) = app.session.mailbox.neural_queue.as_mut() {
                        q.finish(uid);
                        app.session.mailbox_changed();
                    }
                    continue;
                };
                if self.queue.contains(&id) {
                    continue;
                }
                if let Err(reason) = self.begin(app, account, id, JobKind::Incoming, ctx) {
                    self.notice = reason;
                    if let Some(q) = app.session.mailbox.neural_queue.as_mut() {
                        q.retry(uid, now);
                        app.session.mailbox_changed();
                    }
                } else {
                    running.insert(uid);
                }
            }
        }
        if !incoming_blocked {
            self.drive_rescan(app, account, ctx, now);
            running.extend(self.active.iter().map(|job| job.uid));
        }
        // A waiting retry never occupies a network slot or blocks more recent mail.
        if !incoming_blocked {
            for _ in 0..self.queue.len() {
                if self.active.len() >= PARALLEL || self.loading_limit() {
                    break;
                }
                let Some(id) = self.queue.pop_front() else { break };
                if self.manual_wait.get(&id).is_some_and(|r| r.due > now) {
                    self.queue.push_back(id);
                    continue;
                }
                if self.active.iter().any(|job| job.id == id) {
                    continue;
                }
                let uid = app.session.mailbox.message(id).map_or(0, |m| m.uid);
                if let Err(reason) = self.begin(app, account, id, JobKind::Manual, ctx) {
                    self.notice = reason;
                    self.manual_wait.remove(&id);
                } else if uid != 0 {
                    running.insert(uid);
                }
            }
        }
        // Historical backfill runs after incoming and manual items within the 10-job combined cap.
        if app.session.mailbox.neural_history.as_ref().is_some_and(|h| h.is_running()) {
            self.history.poll_batch(app, account, ctx, now, &mut self.notice);
            if !incoming_blocked && let Some(inbox) = app.session.mailbox.folder_of_kind(account, FolderKind::Inbox) {
                let slots = PARALLEL.saturating_sub(self.active.len());
                let due =
                    app.session.mailbox.neural_history.as_ref().filter(|h| h.is_running()).map(|h| h.due(now, &running, slots)).unwrap_or_default();
                let incoming_pending: HashSet<u32> = app
                    .session
                    .mailbox
                    .neural_queue
                    .as_ref()
                    .filter(|q| Some(q.scope()) == app.ui.neural_after)
                    .into_iter()
                    .flat_map(|q| q.pending.keys().copied())
                    .collect();
                let ids: HashMap<_, _> = app.session.mailbox.messages_in(inbox).filter(|m| !m.draft).map(|m| (m.uid, m.id)).collect();
                for uid in due {
                    if self.active.len() >= PARALLEL || self.loading_limit() {
                        break;
                    }
                    if incoming_pending.contains(&uid) {
                        continue;
                    }
                    let Some(id) = ids.get(&uid).copied() else {
                        if let Some(h) = app.session.mailbox.neural_history.as_mut()
                            && h.record_skip(uid)
                        {
                            app.session.mailbox_changed();
                        }
                        continue;
                    };
                    if self.queue.contains(&id) {
                        continue;
                    }
                    if self.processed.contains(&id) || app.session.mailbox.message(id).is_some_and(|m| app.ui.scan_excluded(m)) {
                        if let Some(h) = app.session.mailbox.neural_history.as_mut()
                            && h.record_skip(uid)
                        {
                            app.session.mailbox_changed();
                        }
                        continue;
                    }
                    if let Err(reason) = self.begin(app, account, id, JobKind::History, ctx) {
                        self.notice = reason.clone();
                        if let Some(h) = app.session.mailbox.neural_history.as_mut() {
                            if h.retry(uid, now).is_some_and(|d| d >= PAUSE_DELAY) {
                                h.pause(format!("Paused after repeated errors: {reason}"));
                            }
                            app.session.mailbox_changed();
                        }
                    } else {
                        running.insert(uid);
                    }
                }
            }
            let active_history_jobs = self.active.iter().any(|j| j.kind == JobKind::History);
            self.history.maybe_complete(app, active_history_jobs, &mut self.notice);
            let active_jobs = !self.active.is_empty() || !self.queue.is_empty() || self.scan.is_some();
            let subview = self.editor.is_some() || self.wizard.is_some();
            self.history.maybe_navigate(app, now, active_jobs, subview, self.open, &mut self.notice);
        }
        self.sync_history_status(app);
        let queued = app.session.mailbox.neural_queue.as_ref().filter(|q| Some(q.scope()) == app.ui.neural_after);
        let hist_queued = app.session.mailbox.neural_history.as_ref().filter(|h| h.is_running());
        let delayed: Vec<u64> = queued
            .into_iter()
            .flat_map(|q| q.pending.values().map(|r| r.due))
            .chain(self.manual_wait.values().map(|r| r.due))
            .chain(hist_queued.into_iter().flat_map(|h| h.pending.values().map(|r| r.due)))
            .filter(|&due| due > now)
            .collect();
        self.waiting = delayed.len() + usize::from(self.scan_retry.delay > 0) + usize::from(self.history.scan_retry.delay > 0);
        self.retry_in = delayed
            .into_iter()
            .chain((self.scan_retry.delay > 0).then_some(self.scan_retry.due))
            .chain((self.history.scan_retry.delay > 0).then_some(self.history.scan_retry.due))
            .min()
            .unwrap_or(now)
            .saturating_sub(now)
            .div_ceil(1000);
    }
    pub fn ui(&mut self, app: &mut MailApp, account: Id, ctx: &egui::Context) {
        let key = egui::Id::unique("neural-mail-filter");
        if ctx.data_mut(|d| d.remove_temp::<bool>(key)).unwrap_or(false) {
            self.open = true;
        }
        let opening = app.session.openings();
        if self.history_reopened != Some(opening) {
            self.history_reopened = Some(opening);
            if history::HistoryController::take_reopen_window() && app.session.mailbox.neural_history.as_ref().is_some_and(|h| h.is_running()) {
                self.open = true;
            }
        }
        let filing = self.filing.tick(app, account, ctx);
        if self.filing.initialized || !crate::web::writer() {
            self.drive(app, account, ctx);
        }
        if filing {
            return;
        }
        if self.running() {
            ctx.request_repaint_after(std::time::Duration::from_millis(300));
        }
        if !self.open {
            return;
        }
        let mut opened = true;
        egui::Window::new("Neural Mail Filter").id(egui::Id::unique("neural-filter-window"))
        .default_size(egui::vec2(545.,625.)).min_height(410.).default_pos(egui::pos2(315.,144.)).resizable(true).vscroll(true).open(&mut opened).show(ctx,|ui|{
            if let Some(editor)=&mut self.editor{
                let ready=crate::web::writer() && crate::storage::status()=="Synced";
                if let Some(saved)=editor.show(app,account,ui,ready) {
                    if saved {app.save_rule_changes(ctx); self.notice=format!("{} updated. Jev will use the updated guidance.",editor.name.trim());}
                    self.editor=None;
                }
                return;
            }
            if let Some(wizard)=&mut self.wizard {
                let ready=crate::web::writer() && self.active.is_empty() && self.queue.is_empty() && crate::storage::status()=="Synced";
                if let Some(n)=wizard.ui(&mut app.session,account,ui,ready,&app.ui.never_scan){
                    self.wizard=None;
                    if n>0 {app.save_rule_changes(ctx); self.notice=if n==1 {"Added a filing rule. Jev will use it on the next run.".into()} else {format!("Added {n} filing rules. Jev will use them on the next run.")};}
                }
                return;
            }
            let labels=neural::labels(&app.session.mailbox,account);
            let version=(account,app.session.openings(),app.session.rev());
            if self.counted_at!=Some(version){
                self.counts=neural::totals(&app.session.mailbox,account,&labels);
                self.counted_at=Some(version);
            }
            ui.spacing_mut().item_spacing.y=7.;
            ui.horizontal(|ui|{
                if ui.add_enabled(crate::web::writer(),egui::Button::new("+ New category")).clicked(){
                    self.editor=Some(CategoryEditor::default());
                }
                ui.with_layout(egui::Layout::right_to_left(egui::Align::Center),|ui|{
                    if ui.button("Manage Rules…").clicked(){
                        self.open=false;
                        let _=app.run("ui.dialog",json!({"name":"rules"}));
                    }
                    if ui.button("Suggest categories...").on_hover_text("Find gaps using only messages in memory").clicked(){
                        self.wizard=Some(crate::category_wizard::Wizard::scan(&app.session,account,&app.ui.never_scan));
                    }
                });
            });
            if ui.button("Learned Filing").on_hover_text("Manage future matches or undo the last batch").clicked(){self.filing.show(ctx,None,String::new());}
            self.exclusions(app,ui);
            ui.label("A message can have several categories. The first matching rule decides its folder.");
            if labels.is_empty(){
                ui.group(|ui|{
                    ui.strong("Start with eight filing rules");
                    ui.label("Travel, Careers, Receipts, Orders, Finance, Technology, Newsletters and Promotions");
                    if ui.button("Create categories and folders").clicked(){
                        for (name,hint,color) in neural::STARTERS{
                            if let Err(e)=neural::add(&mut app.session,account,name,hint,color,None){self.notice=e;break;}
                        }
                        app.save_rule_changes(ctx);
                    }
                });
            } else {
                egui::ScrollArea::vertical().max_height(268.).id_salt("filter-rules").show(ui,|ui|{
                    egui::Grid::new("filter-folders").num_columns(6).min_col_width(46.).spacing([14.,6.]).striped(true).show(ui,|ui|{
                        ui.strong("Category");
                        ui.strong("Total").on_hover_text("Tagged messages in local folders and the loaded Inbox page, including read mail");
                        ui.strong("Unread");
                        ui.strong("Move to");
                        ui.label("");ui.label("");
                        ui.end_row();
                        for (l,(total,unread)) in labels.iter().zip(&self.counts){
                            let Rgb(r,g,b)=l.color;
                            ui.horizontal(|ui|{
                                let (rect,_)=ui.allocate_exact_size(egui::vec2(11.,11.),egui::Sense::hover());
                                ui.painter().rect_filled(rect,2.,egui::Color32::from_rgb(r,g,b));
                                ui.add_sized([130.,20.],egui::Label::new(&l.name).truncate()).on_hover_text(&l.hint);
                            });
                            if *total>0{ui.strong(total.to_string());}else{ui.weak("0");}
                            ui.label(unread.to_string());
                            let folder_name=app.session.mailbox.folder(l.folder).map_or("",|f|&f.name);
                            ui.add_sized([135.,20.],egui::Label::new(folder_name).truncate()).on_hover_text(folder_name);
                            if ui.add_enabled(crate::web::writer(),egui::Button::new("Edit")).on_hover_text("Refine this category for Jev").clicked(){
                                self.editor=Some(CategoryEditor::edit(l));
                            }
                            if ui.add_enabled(crate::web::writer()&&app.session.mailbox.folder(l.folder).is_some_and(|f|f.remote.is_empty()),egui::Button::new("Find missed mail")).clicked(){
                                self.filing.show(ctx,None,l.name.clone());
                            }
                            ui.end_row();
                        }
                    });
                });
            }
            ui.separator();
            let inbox=app.session.mailbox.folder_of_kind(account,FolderKind::Inbox);
            let ids:Vec<Id>=app.session.sel.messages.iter().copied().filter(|id|app.session.mailbox.message(*id).is_some_and(|m|!app.ui.scan_excluded(m)&&Some(m.folder)==inbox&&m.uid!=0&&!m.draft)).collect();
            let mut auto=app.ui.neural_after.is_some();
            if ui.add_enabled(crate::web::writer()&&(!labels.is_empty()||app.ui.neural_spam||auto),egui::Checkbox::new(&mut auto,"Automatically filter incoming mail on every page")).changed(){
                self.cancel_kind(JobKind::Incoming);
                app.ui.neural_after=if auto{
                    inbox.and_then(|id|app.session.mailbox.folder(id)).filter(|f|f.uid_validity!=0).map(|f|(account,f.uid_validity,f.uid_seen))
                }else{None};
                app.session.mailbox.neural_queue=app.ui.neural_after.map(Queue::new);
                app.session.mailbox_changed();
            }
            ui.add_enabled_ui(crate::web::writer(),|ui|spam::settings(ui,&mut app.ui.neural_spam,&mut app.ui.neural_luna_review));
            if self.reviewed>0 {
                ui.weak(format!("Luna reviewed {} · {} confirmed junk · {} held in Inbox",self.reviewed,self.confirmed,self.held));
            }
            if auto{
                let pending=app.session.mailbox.neural_queue.as_ref().map_or(0,|q|q.pending.len());
                ui.weak(format!("{} new checked this session · {} queued or active · {} sent to Junk",self.background_checked,pending,self.junk));
            }
            if self.waiting>0{ui.label(format!("{} waiting · next retry in {}s",self.waiting,self.retry_in));}
            ui.add_enabled(crate::web::writer() && auto && app.ui.neural_spam,egui::Checkbox::new(&mut app.ui.identity_scan,"Identity Scanner · first-time business senders"))
                .on_hover_text("Requires automatic filtering and junk screening. For sensitive requests, Luna High researches the public name and domain on the company website, LinkedIn and public listings. Uses API credits.");
            if let Some(note) = self.identities.note { ui.small(note); }
            if app.ui.neural_spam && app.ui.neural_luna_review {
                ui.weak("Jev receives the sender domain, role, subject and up to 2,400 characters. MailCraft masks common addresses and links before sharing. Luna sees the same excerpt for borderline junk.");
            }else{
                ui.weak("Jev receives the sender domain, role, subject and up to 2,400 characters. MailCraft masks common addresses and links. Attachments stay private. Filing stays local.");
            }
            ui.separator();
            self.rescan_ui(app,ui);
            let mut history_actions = history::UiActions::default();
            self.history.ui(app, account, ui, !labels.is_empty() || app.ui.neural_spam, &mut history_actions, &mut self.notice);
            if history_actions.cancel_history {
                self.stop_rescan();
                self.cancel_kind(JobKind::History);
            }
            if history_actions.reset_processed {
                self.processed.clear();
            }
            if history_actions.resync_filed {
                // Only an explicit full rerun should forget previous decisions from this tab.
                self.processed.clear();
                self.resync_filed(app, account);
            }
            self.sync_history_status(app);
            let busy = self.running();
            let ready = crate::web::writer()&&!busy&&(!labels.is_empty()||app.ui.neural_spam)&&!app.offline()&&!app.syncing()&&crate::storage::status()=="Synced";
            if busy {
                ctx.request_repaint_after(std::time::Duration::from_millis(300));
            }
            ui.separator();
            ui.horizontal(|ui|{
                if busy{
                    ui.spinner();
                    ui.strong(self.status(false));
                    if ui.button("Stop").clicked(){
                        if self.active.iter().any(|j|j.kind==JobKind::Incoming){
                            app.ui.neural_after=None;
                            app.session.mailbox.neural_queue=None;
                            app.session.mailbox_changed();
                            self.cancel_kind(JobKind::Incoming);
                        }
                        if self.history_active {
                            if let Some(h)=app.session.mailbox.neural_history.as_mut() {
                                h.pause("Paused by user.");
                                app.session.mailbox_changed();
                            }
                            self.cancel_kind(JobKind::History);
                            self.sync_history_status(app);
                        }
                        self.stop_rescan(); self.cancel_kind(JobKind::Manual);self.notice="Stopped".into();
                    }
                }else{
                    let mut recent=neural::recent(&app.session.mailbox,account,&self.processed);
                    recent.retain(|id|app.session.mailbox.message(*id).is_some_and(|m|!app.ui.scan_excluded(m)));
                    if ui.add_enabled(ready&&!recent.is_empty()&&crate::web::page_number()==0,egui::Button::new(format!("Filter newest {}",recent.len())))
                        .on_hover_text("Run once on the most recent Inbox messages. Read and unread flags stay unchanged.").clicked(){
                        self.enqueue(recent,ctx);
                    }
                    if ui.add_enabled(ready&&!ids.is_empty(),egui::Button::new(format!("Filter selected ({})",ids.len()))).clicked(){
                        self.enqueue(ids,ctx);
                    }
                    ui.weak(self.status(auto));
                }
            });
            if self.requested>0{
                ui.add(egui::ProgressBar::new(self.ran as f32/self.requested as f32).desired_width(ui.available_width())
                    .text(format!("{} of {} checked  ·  {} filed  ·  {} left in Inbox",self.ran,self.requested,self.filed,self.ran.saturating_sub(self.filed))));
            }
            if !self.notice.is_empty(){ui.label(&self.notice);}
            else if !busy{ui.weak("Uncertain matches stay in Inbox.");}
        });
        self.open &= opened;
        if !self.open {
            self.wizard = None;
            self.editor = None;
        }
    }
}
