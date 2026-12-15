// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Explicit, review-only contextual actions. All provider access stays in the relay.
use crate::smart_context::{Review, collect};
use crate::smart_tools::{GROUPS, TOOLS, system_prompt};
use mailcraft_ui_egui::{MailApp, widgets};
use serde_json::json;
use std::sync::{
    Arc,
    atomic::{AtomicBool, Ordering},
    mpsc,
};

#[derive(Default)]
pub struct SmartWindow {
    open: bool,
    index: usize,
    draft: Option<u64>,
    question: String,
    review: Option<Review>,
    output: String,
    note: Option<&'static str>,
    pending: Option<mpsc::Receiver<Result<String, &'static str>>>,
    cancel: Arc<AtomicBool>,
}
impl SmartWindow {
    fn clear(&mut self) {
        self.cancel.store(true, Ordering::Relaxed);
        self.pending = None;
        self.review = None;
        self.note = None;
        self.output.clear();
    }
    pub fn activity(&self, rows: &mut mailcraft_ui_egui::message_activity::MessageActivity) {
        if self.pending.is_some()
            && let Some(view) = &self.review
        {
            for (id, _) in &view.refs {
                if *id != 0 {
                    rows.report(*id, "Reviewing mail");
                }
            }
        }
    }
    fn refresh(&mut self, app: &mut MailApp) {
        self.clear();
        match collect(app, self.index, self.draft, &self.question) {
            Ok(view) => self.review = Some(view),
            Err(reason) => self.note = Some(reason),
        }
    }
    fn same(&self, app: &mut MailApp) -> bool {
        self.review.as_ref().is_some_and(|v| collect(app, self.index, self.draft, &self.question).as_ref() == Ok(v))
    }
    fn ask(&mut self, app: &mut MailApp, ctx: &egui::Context) {
        if !self.same(app) {
            self.refresh(app);
            self.note = Some("Mail changed. Check the new preview before continuing.");
            return;
        }
        let Some(view) = &self.review else { return };
        let Some(prompt) = system_prompt(self.index) else { return };
        let data = json!([{"role":"system","content":prompt},{"role":"user","content":view.text}]);
        let (tx, rx) = mpsc::channel();
        self.pending = Some(rx);
        self.cancel = Arc::default();
        self.output.clear();
        self.note = None;
        let cancel = self.cancel.clone();
        let ctx = ctx.clone();
        wasm_bindgen_futures::spawn_local(async move {
            let result = crate::assistant::complete(&ctx, data, cancel).await;
            let _ = tx.send(result);
            ctx.request_repaint();
        });
    }
    fn poll(&mut self, app: &mut MailApp) {
        let Some(reply) = self.pending.as_ref().map(mpsc::Receiver::try_recv) else { return };
        if matches!(reply, Err(mpsc::TryRecvError::Empty)) {
            return;
        }
        self.pending = None;
        if !self.same(app) {
            self.clear();
            self.note = Some("Mail changed during review. Refresh the preview.");
            return;
        }
        match reply {
            Ok(Ok(text)) => {
                let count = self.review.as_ref().map_or(0, |v| v.refs.len());
                if crate::smart_context::valid_answer(&text, count) {
                    self.output = text;
                } else {
                    self.note = Some("The answer lacked valid evidence or included unsafe text. Try a smaller selection.")
                }
            }
            Ok(Err(e)) => self.note = Some(e),
            Err(_) => self.note = Some("The review stopped. Try again."),
        }
    }
    pub fn ui(&mut self, app: &mut MailApp, ctx: &egui::Context) {
        if let Some((index, draft)) = ctx.data_mut(|d| d.remove_temp::<(usize, u64)>(egui::Id::unique("smart-tools"))) {
            self.index = index.min(TOOLS.len() - 1);
            self.draft = (draft != 0).then_some(draft);
            self.question.clear();
            self.open = true;
            self.refresh(app);
        }
        if !self.open {
            return;
        }
        if let Some(view) = &self.review
            && (view.opening != app.session.openings()
                || view.refs.iter().any(|(id, _)| *id != 0 && app.session.mailbox.message(*id).is_none_or(|m| app.ui.scan_excluded(m))))
        {
            self.clear();
            self.note = Some("The selected mail changed. Refresh the preview.")
        }
        self.poll(app);
        let mut open = true;
        egui::Window::new("Smart tools").id(egui::Id::unique("smart-review")).default_width(580.).resizable(true).vscroll(true).open(&mut open).show(
            ctx,
            |ui| {
                ui.spacing_mut().item_spacing.y = 9.;
                let mut group = self.index / 5;
                let prior = self.index;
                let idle = self.pending.is_none();
                ui.add_enabled_ui(idle, |ui| {
                    ui.horizontal_wrapped(|ui| {
                        for (i, title) in GROUPS.iter().enumerate() {
                            if ui.selectable_value(&mut group, i, *title).changed() {
                                self.index = i * 5;
                            }
                        }
                    });
                    ui.separator();
                    ui.horizontal_wrapped(|ui| {
                        for (i, tool) in TOOLS.iter().enumerate().skip(group * 5).take(5) {
                            ui.selectable_value(&mut self.index, i, tool.title).on_hover_text(tool.help);
                        }
                    });
                });
                if prior != self.index {
                    self.refresh(app)
                }
                let Some(tool) = TOOLS.get(self.index) else { return };
                ui.label(tool.help);
                if group == 0 {
                    ui.weak(if app.session.sel.messages.len() > 1 {
                        "Up to 12 selected messages, most recently selected first."
                    } else {
                        "Up to 12 recent downloaded Inbox messages. Select several messages to narrow the review."
                    });
                }
                if self.index == 4 {
                    let edit = egui::TextEdit::singleline(&mut self.question)
                        .hint_text("Ask a question about this mail")
                        .desired_width(f32::INFINITY)
                        .char_limit(500);
                    if ui.add_enabled(idle, edit).changed() {
                        self.clear();
                    }
                }
                if let Some(view) = &self.review {
                    ui.horizontal_wrapped(|ui| {
                        ui.strong("Sources");
                        for (i, (id, title)) in view.refs.iter().enumerate() {
                            let label = format!("M{}", i + 1);
                            if *id == 0 {
                                ui.label("M1 · Draft");
                            } else if ui.link(label).on_hover_text(title).clicked() {
                                let _ = app.run("mail.select", json!({"id":*id,"elsewhere":true}));
                            }
                        }
                    });
                    egui::CollapsingHeader::new(format!("Text to share · {} characters", view.text.chars().count()))
                        .id_salt(("smart-view", self.index))
                        .default_open(self.index == 4)
                        .show(ui, |ui| {
                            egui::ScrollArea::vertical().id_salt("smart-preview").max_height(160.).show(ui, |ui| {
                                ui.add(egui::Label::new(&view.text).selectable(true).wrap());
                            });
                        });
                    ui.weak("Only this preview goes through your relay. Verify details before acting. Nothing is sent to a recipient.");
                }
                ui.horizontal_wrapped(|ui| {
                    if idle {
                        if self.review.is_some() && widgets::primary_button(ui, "Run review", !app.offline()).clicked() && !app.offline() {
                            self.ask(app, ctx)
                        }
                        if widgets::plain_button(ui, if self.review.is_some() { "Refresh preview" } else { "Preview" }).clicked() {
                            self.refresh(app)
                        }
                        if app.offline() {
                            ui.weak("Work online to run this review.");
                        }
                    } else {
                        ui.spinner();
                        ui.label("Reviewing sources…");
                        if widgets::plain_button(ui, "Stop").clicked() {
                            self.cancel.store(true, Ordering::Relaxed);
                            self.pending = None;
                            self.note = Some("Stopped.")
                        }
                    }
                });
                if let Some(note) = self.note {
                    ui.label(note);
                }
                if !self.output.is_empty() {
                    ui.separator();
                    ui.horizontal_wrapped(|ui| {
                        ui.strong(tool.title);
                        if widgets::plain_button(ui, "Copy result").clicked() {
                            ctx.copy_text(self.output.clone());
                            self.note = Some("Copied.");
                        }
                    });
                    ui.group(|ui| {
                        ui.add(egui::Label::new(&self.output).selectable(true).wrap());
                    });
                }
            },
        );
        if !open {
            self.clear();
            self.open = false;
            self.question.clear();
        }
    }
}
