// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! A preview is tied to the mailbox and the exact settings that produced it.
use super::*;
use neural::{Destination, Pattern};
use serde::Deserialize;
type Rx = mpsc::Receiver<Result<Vec<u8>>>;
#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
struct Choice {
    target: Destination,
    had: bool,
    undo: bool,
    local: Id,
    identity: String,
}
#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
struct DeviceChange {
    local: Id,
    important: Option<bool>,
    read: Option<bool>,
    trash: bool,
}
#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
struct Op {
    change: Option<DeviceChange>,
    #[serde(rename = "UID")]
    uid: u32,
    choice: Choice,
    message: Option<Message>,
}
#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
struct Changes {
    stamp: String,
    epoch: u32,
    patterns: Option<Vec<Pattern>>,
    locked: HashSet<u32>,
    ops: Vec<Op>,
    index: mirror::Index,
}
#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
struct Example {
    subject: String,
    sender: String,
}
#[derive(Default, Deserialize)]
#[serde(default, rename_all = "PascalCase")]
struct Options {
    stamp: String,
    categories: Option<Vec<String>>,
    patterns: Option<Vec<Pattern>>,
    suggestions: Option<Vec<String>>,
    sender: String,
    subject: String,
    undo: bool,
    matches: usize,
    protected: usize,
    examples: Option<Vec<Example>>,
}
#[derive(Default)]
struct Dialog {
    seed: Option<(Id, u32, u32)>,
    category: String,
    scope: &'static str,
    phrase: String,
    sender: String,
    keep: bool,
    existing: bool,
    future: bool,
    options: Options,
    preview: Option<Options>,
    pending: Option<(&'static str, Rx)>,
    note: String,
}
#[derive(Default)]
pub(super) struct Filing {
    scope: Option<(u64, Id, u32)>,
    stamp: String,
    locked: HashSet<u32>,
    patterns: Vec<Pattern>,
    next: f64,
    sync: Option<Rx>,
    dialog: Option<Dialog>,
    pub(super) initialized: bool,
}
fn send(ctx: &egui::Context, body: serde_json::Value) -> Rx {
    let (tx, rx) = mpsc::channel();
    let ctx = ctx.clone();
    wasm_bindgen_futures::spawn_local(async move {
        let _ = tx.send(request("/store/filing", Some(body), Arc::default(), 11 << 20).await.map_err(str::to_owned));
        ctx.request_repaint();
    });
    rx
}
impl Filing {
    pub(super) fn locked(&self, epoch: u32, uid: u32) -> bool {
        self.scope.is_some_and(|(_, _, e)| e == epoch) && self.locked.contains(&uid)
    }
    pub(super) fn route(&self, m: &Message, epoch: u32) -> Option<Destination> {
        if self.locked(epoch, m.uid) {
            return Some(Destination { keep: true, ..Default::default() });
        }
        if self.scope.is_none_or(|(_, a, e)| e != epoch || a != m.account) {
            return None;
        }
        neural::learned(m, &self.patterns)
    }
    pub(super) fn show(&mut self, ctx: &egui::Context, seed: Option<(Id, u32, u32)>, category: String) {
        let mut d = Dialog { seed, category, scope: if seed.is_some() { "one" } else { "sender" }, existing: seed.is_none(), ..Default::default() };
        d.submit(ctx, "options");
        self.dialog = Some(d);
    }
    fn receive(&mut self, app: &mut MailApp, account: Id, epoch: u32, bytes: &[u8]) -> Result<bool> {
        if bytes.is_empty() {
            return Ok(false);
        }
        let changes: Changes = serde_json::from_slice(bytes).map_err(|_| "Invalid filing response")?;
        if changes.epoch != epoch {
            return Err("Inbox changed".into());
        }
        self.locked = changes.locked;
        self.patterns = changes.patterns.unwrap_or_default();
        self.stamp = changes.stamp;
        if changes.ops.is_empty() {
            return Ok(false);
        }
        let inbox = app.session.mailbox.folder_of_kind(account, FolderKind::Inbox).ok_or("Missing Inbox")?;
        if !changes.index.rows.is_empty() {
            let req = sync_request(&app.session, account).map_err(|_| "Inbox unavailable")?;
            let delta = mirror::delta(&req, changes.index, false)?;
            if !delta.new.is_empty() {
                let sync = SyncResult { account, email: req.account.email, folders: vec![delta], ..Default::default() };
                apply_sync(&mut app.session, sync).map_err(|_| "Could not receive the new mail")?;
            }
        }
        let mut changed = false;
        for op in changes.ops {
            let mut c = op.choice;
            if let Some(update) = &op.change {
                c.local = update.local;
            }
            let mb = &mut app.session.mailbox;
            if let Some(m) = op.message
                && m.account == account
                && m.id != 0
                && (c.local == 0 || m.id == c.local)
                && m.folder == inbox
                && m.uid == op.uid
                && !m.draft
                && (op.change.is_some() || !app.ui.scan_excluded(&m))
            {
                if mb.message(m.id).is_none() {
                    mb.messages.insert(m.id, Arc::new(m));
                }
            }
            let id = if c.local != 0 {
                c.local
            } else {
                let Some(m) = mb.messages_in(inbox).find(|m| m.uid == op.uid) else { continue };
                m.id
            };
            let Some(m) = mb.message(id) else { continue };
            if let Some(update) = op.change {
                if m.account != account
                    || m.draft
                    || !mb.imap_key(m).is_some_and(|k| k.uid == op.uid && k.uid_validity == epoch && k.remote.eq_ignore_ascii_case("INBOX"))
                {
                    continue;
                }
                if update.trash {
                    if let Ok(target) = crate::gmail_trash::resolve_message(&app.session, id)
                        && crate::gmail_trash::stage(&mut app.session, &target)
                        && crate::gmail_trash::apply_success(&mut app.session, &target)
                    {
                        changed = true
                    }
                    continue;
                }
                if let Some(important) = update.important {
                    mb.learned_importance.manual(id, important);
                }
                if let Some(read) = update.read
                    && let Ok(msg) = mb.message_mut(id)
                {
                    // Keep the previous remote baseline until a fresh Gmail scan
                    // acknowledges the change. An older scan can still be in flight.
                    msg.read = read;
                }
                app.session.mailbox_changed();
                changed = true;
                continue;
            }
            if m.account != account || m.draft || app.ui.scan_excluded(m) || (!c.identity.is_empty() && m.message_id != c.identity) {
                continue;
            }
            if c.undo {
                if !mb.imap_key(m).is_some_and(|k| k.uid == op.uid && k.uid_validity == epoch && k.remote.eq_ignore_ascii_case("INBOX")) {
                    continue;
                }
            } else if m.folder != inbox || m.uid != op.uid {
                continue;
            }
            if neural::correct(&mut app.session, account, id, &c.target, c.undo, c.had).is_ok() {
                changed = true
            }
        }
        Ok(changed)
    }
    pub(super) fn tick(&mut self, app: &mut MailApp, account: Id, ctx: &egui::Context) -> bool {
        let mb = &app.session.mailbox;
        let inbox = mb.folder_of_kind(account, FolderKind::Inbox);
        let epoch = inbox.and_then(|id| mb.folder(id)).map_or(0, |f| f.uid_validity);
        let scope = Some((app.session.openings(), account, epoch));
        if self.scope != scope {
            *self = Self { scope, ..Default::default() }
        }
        let now = js_sys::Date::now();
        if let Some(id) = ctx.data_mut(|d| d.remove_temp::<Id>(egui::Id::unique("file-similar")))
            && let Some(m) = mb.message(id).filter(|m| Some(m.folder) == inbox && m.uid > 0 && !app.ui.scan_excluded(m))
        {
            self.show(ctx, Some((id, m.uid, epoch)), String::new());
        }
        let writer = crate::web::writer();
        let ready = writer && crate::web::clean() && !app.syncing() && !app.offline();
        if let Some(d) = &mut self.dialog {
            let mut open = true;
            let mut refresh = false;
            egui::Window::new("Learned Filing")
                .default_size(egui::vec2(440., 260.))
                .default_pos(egui::pos2(345., 158.))
                .max_height(550.)
                .vscroll(true)
                .collapsible(false)
                .open(&mut open)
                .show(ctx, |ui| {
                    refresh = d.draw(ui, ctx, ready);
                });
            if !open {
                self.dialog = None
            }
            if refresh {
                self.next = 0.;
                self.sync = None;
                self.stamp.clear();
                self.initialized = false
            }
        }
        if !writer || epoch == 0 {
            self.initialized = true;
            return self.dialog.is_some();
        }
        if ready && let Some(answer) = self.sync.as_ref().and_then(|rx| rx.try_recv().ok()) {
            self.sync = None;
            self.initialized = true;
            self.next = now + 10000.;
            if matches!(answer.and_then(|raw| self.receive(app, account, epoch, &raw)), Ok(true)) {
                self.next = now + 700.;
                ctx.data_mut(|d| d.insert_temp(egui::Id::unique("learned-refresh"), true));
                ctx.request_repaint();
            }
        } else if ready && self.sync.is_none() && now >= self.next {
            self.sync = Some(send(ctx, json!({"Action":"sync","Known":self.stamp})));
        }
        ctx.request_repaint_after(std::time::Duration::from_millis(if !self.initialized {
            500
        } else {
            (self.next - now).clamp(1000., 10000.) as u64
        }));
        self.dialog.is_some()
    }
}
impl Dialog {
    fn submit(&mut self, ctx: &egui::Context, action: &'static str) {
        let (local, uid, epoch) = self.seed.unwrap_or_default();
        let stamp = if action == "apply" { self.preview.as_ref().map(|v| v.stamp.as_str()).unwrap_or_default() } else { "" };
        let body = json!({"Action":action,"UID":uid,"Local":local,"Epoch":epoch,"Scope":self.scope,"Sender":self.sender,"Phrase":self.phrase,"Category":self.category,"Keep":self.keep,"Existing":self.existing&&self.scope!="one","Future":self.future&&self.scope!="one","Stamp":stamp});
        self.pending = Some((action, send(ctx, body)));
    }
    fn draw(&mut self, ui: &mut egui::Ui, ctx: &egui::Context, ready: bool) -> bool {
        let mut refresh = false;
        if let Some((action, reply)) = self.pending.as_ref().and_then(|(a, rx)| rx.try_recv().ok().map(|r| (*a, r))) {
            self.pending = None;
            self.preview = None;
            match reply.and_then(|raw| serde_json::from_slice::<Options>(&raw).map_err(|_| "Cannot load filing choices.".into())) {
                Ok(v) if action == "options" => {
                    self.sender = v.sender.clone();
                    if self.category.is_empty() && self.seed.is_some() {
                        self.category = v.categories.as_ref().and_then(|c| c.first()).cloned().unwrap_or_default()
                    }
                    self.options = v;
                }
                Ok(v) if action == "preview" => {
                    self.note.clear();
                    self.preview = Some(v)
                }
                Ok(_) => {
                    refresh = true;
                    *self = Self {
                        note: match action {
                            "undo" => "Last batch undone.",
                            "forget" => "Future match removed. Filed mail stays where it is.",
                            _ => "Saved. MailCraft will sync these changes.",
                        }
                        .into(),
                        ..Default::default()
                    };
                    self.submit(ctx, "options");
                }
                Err(e) => {
                    self.note = e;
                }
            }
        }
        if !self.note.is_empty() {
            ui.label(&self.note);
        }
        if self.pending.is_some() {
            ui.spinner();
            return refresh;
        }
        if self.options.stamp.is_empty() {
            if ui.button("Reload choices").clicked() {
                self.submit(ctx, "options")
            }
            return refresh;
        }
        ui.spacing_mut().item_spacing.y = 7.;
        if let Some(p) = &self.preview {
            let dest = if self.keep { "Inbox" } else { &self.category };
            let noun = if p.matches == 1 { "message" } else { "messages" };
            ui.strong(format!("{} Inbox {noun} \u{2192} {dest}", p.matches));
            if self.future && self.scope != "one" {
                ui.label("Also remember this match for new arrivals.");
            }
            for e in p.examples.iter().flatten() {
                ui.group(|ui| {
                    ui.label(&e.subject);
                    ui.weak(&e.sender);
                });
            }
            if p.matches > 5 {
                ui.weak(format!("Showing 5 of {}.", p.matches));
            }
            if p.protected > 0 {
                ui.weak(format!("{} earlier decisions protected.", p.protected));
            }
            if p.matches > 500 {
                ui.label("Narrow the match to 500 or fewer messages.");
            }
            let count = p.matches;
            ui.horizontal(|ui| {
                if ui.button("Edit match").clicked() {
                    self.preview = None;
                }
                if ui.add_enabled(ready && (1..=500).contains(&count), egui::Button::new(format!("Apply to {count}"))).clicked() {
                    self.submit(ctx, "apply")
                }
            });
            return refresh;
        }
        if self.seed.is_some() || !self.category.is_empty() {
            if self.seed.is_some() {
                ui.strong(&self.options.subject);
                ui.weak(&self.sender);
                ui.horizontal_wrapped(|ui| {
                    ui.radio_value(&mut self.scope, "one", "This message");
                    ui.radio_value(&mut self.scope, "thread", "Thread");
                    ui.radio_value(&mut self.scope, "sender", "Sender");
                    ui.radio_value(&mut self.scope, "similar", "Sender + subject");
                });
            } else {
                ui.strong(format!("Find missed mail for {}", self.category));
                ui.label("Exact sender address");
                ui.text_edit_singleline(&mut self.sender);
                for s in self.options.suggestions.iter().flatten() {
                    if ui.link(s).clicked() {
                        self.sender = s.clone()
                    }
                }
                ui.horizontal(|ui| {
                    ui.radio_value(&mut self.scope, "sender", "Sender");
                    ui.radio_value(&mut self.scope, "similar", "Sender + subject");
                });
            }
            if self.scope == "similar" {
                ui.add(egui::TextEdit::singleline(&mut self.phrase).hint_text("Subject contains at least 3 characters"));
            }
            if self.scope != "one" {
                if self.seed.is_some() {
                    ui.checkbox(&mut self.existing, "Include other matching Inbox mail");
                }
                ui.checkbox(&mut self.future, "Remember for future mail");
                if self.future {
                    ui.weak("Runs with automatic filtering. Conflicting matches stay in Inbox.");
                }
            }
            if self.seed.is_some() {
                ui.horizontal(|ui| {
                    ui.label("Destination");
                    egui::ComboBox::from_id_salt("filing-category").selected_text(if self.keep { "Keep in Inbox" } else { &self.category }).show_ui(
                        ui,
                        |ui| {
                            if ui.selectable_label(self.keep, "Keep in Inbox").clicked() {
                                self.keep = true
                            }
                            for name in self.options.categories.iter().flatten() {
                                if ui.selectable_label(!self.keep && self.category == *name, name).clicked() {
                                    self.keep = false;
                                    self.category = name.clone()
                                }
                            }
                        },
                    );
                });
            }
            ui.weak("Only unfiled Inbox mail. Gmail stays unchanged. Preview uses no AI credits.");
            if ui
                .add_enabled(
                    ready && (self.keep || !self.category.is_empty()) && (self.scope != "similar" || self.phrase.trim().chars().count() >= 3),
                    egui::Button::new("Preview matches"),
                )
                .clicked()
            {
                self.submit(ctx, "preview")
            }
            ui.separator();
        }
        if !ready {
            ui.weak("Waiting for the editing tab to finish syncing.");
        }
        if self.options.undo && ui.add_enabled(ready, egui::Button::new("Undo last batch")).clicked() {
            self.pending = Some(("undo", send(ctx, json!({"Action":"undo","Stamp":self.options.stamp}))));
        }
        ui.strong("Future matches");
        if self.options.patterns.as_ref().is_none_or(Vec::is_empty) {
            ui.weak("No saved matches yet.");
        }
        for p in self.options.patterns.iter().flatten() {
            ui.horizontal_wrapped(|ui| {
                ui.label(format!("{} → {}", p.description(), p.target.title()));
                if ui.add_enabled(ready, egui::Button::new("Forget")).clicked() {
                    self.pending = Some(("forget", send(ctx, json!({"Action":"forget","ID":p.id,"Stamp":self.options.stamp}))));
                }
            });
        }
        refresh
    }
}
