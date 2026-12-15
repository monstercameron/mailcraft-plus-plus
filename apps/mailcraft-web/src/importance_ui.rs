// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Owner feedback stays ephemeral until reduced to a local importance rule.
use super::{Lesson, arrival};
use mailcraft_ui_egui::{MailApp, message_activity::MessageActivity, now_ms};
use std::{
    collections::VecDeque,
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
        mpsc,
    },
    time::Duration,
};

struct Feedback {
    lesson: Lesson,
    why: String,
    sender_only: bool,
    anchor: egui::Pos2,
    deadline: Option<f64>,
}

struct Request {
    feedback: Feedback,
    stop: Arc<AtomicBool>,
    response: mpsc::Receiver<Option<String>>,
}
impl Drop for Request {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::Relaxed);
    }
}

#[derive(Default)]
pub struct Trainer {
    prompt: Option<Feedback>,
    queued: VecDeque<Feedback>,
    working: Option<Request>,
    manage: bool,
    scanned: Option<(u64, u64)>,
    preview: Option<(u64, u64, usize, usize, usize)>,
}
impl Trainer {
    pub fn clear(&mut self, ctx: &egui::Context) {
        *self = Self::default();
        ctx.data_mut(|d| {
            d.remove::<(u64, bool)>(egui::Id::unique("learn-importance"));
            d.remove::<bool>(egui::Id::unique("importance-rules"));
        });
    }

    pub fn activity(&self, activity: &mut MessageActivity) {
        if let Some(w) = &self.working {
            activity.report(w.feedback.lesson.rule.message, "Learning importance");
        }
    }

    pub fn update(&mut self, app: &mut MailApp, ctx: &egui::Context, active: bool) {
        if !active || app.is_opening() {
            self.clear(ctx);
            return;
        }
        self.manage |= ctx.data_mut(|d| d.remove_temp::<bool>(egui::Id::unique("importance-rules"))).unwrap_or(false);
        if let Some((id, important)) = ctx.data_mut(|d| d.remove_temp::<(u64, bool)>(egui::Id::unique("learn-importance"))) {
            if self.working.as_ref().is_some_and(|w| w.feedback.lesson.rule.message == id) {
                self.working = None;
            }
            self.queued.retain(|f| f.lesson.rule.message != id);
            if let Some(prev) = self.prompt.take().filter(|p| p.lesson.rule.message != id && p.deadline.is_some_and(|t| t <= now_ms())) {
                self.enqueue(app, prev);
            }
            if let Some(lesson) = Lesson::capture(app, id, important) {
                self.prompt = Some(Feedback {
                    lesson,
                    why: String::new(),
                    sender_only: false,
                    anchor: ctx.pointer_latest_pos().unwrap_or_default() + egui::vec2(10., 10.),
                    deadline: Some(now_ms() + 6000.),
                });
            } else {
                app.status("Importance changed for this message only. Learning unavailable for private or excluded mail.");
            }
        }
        self.feedback(app, ctx);
        self.train(app, ctx);
        self.rules(app, ctx);
        // With Jev enabled its incoming queue runs this after junk review.
        // Otherwise check loaded Inbox headers once per revision. No network or backfill.
        let rev = (app.session.openings(), app.session.rev());
        if app.ui.neural_after.is_none() && self.scanned != Some(rev) {
            self.scanned = Some(rev);
            let mb = &app.session.mailbox;
            if let Some(f) = mb.inbox().and_then(|id| mb.folder(id))
                && let Some(floor) =
                    mb.learned_importance.rules.iter().filter(|r| r.epoch == f.uid_validity && r.account == f.account).map(|r| r.after).min()
            {
                let candidates: Vec<_> = mb
                    .messages_in(f.id)
                    .filter(|m| m.uid > floor && !mb.learned_importance.marks.contains_key(&m.id))
                    .map(|m| (m.id, f.uid_validity, m.uid))
                    .collect();
                let mut changed = false;
                for (id, epoch, uid) in candidates {
                    changed |= arrival(app, id, epoch, uid);
                }
                if changed {
                    app.session.mailbox_changed();
                }
            }
        }
    }

    fn feedback(&mut self, app: &mut MailApp, ctx: &egui::Context) {
        let Some(f) = self.prompt.as_mut() else { return };
        if !f.lesson.current(app) {
            self.prompt = None;
            return;
        }
        let mut open = true;
        let mut learn = false;
        let mut skip = false;
        let title = if f.lesson.rule.important { "Marked important" } else { "Removed importance" };
        egui::Window::new(title)
            .id(egui::Id::unique("importance-feedback"))
            .open(&mut open)
            .fixed_pos(f.anchor)
            .collapsible(false)
            .resizable(false)
            .default_width(310.)
            .show(ctx, |ui| {
                ui.set_width(310.);
                ui.label("Learn from similar mail by this sender?");
                ui.weak(&f.lesson.rule.sender);
                let why = ui.add(egui::TextEdit::singleline(&mut f.why).hint_text("Why? (optional)").char_limit(180).desired_width(f32::INFINITY));
                let broad = ui.checkbox(&mut f.sender_only, "Apply to all future mail from this sender");
                if why.has_focus() || why.changed() || broad.changed() {
                    f.deadline = None;
                }
                ui.small("One masked excerpt goes to the assistant. Future mail is matched locally.");
                let mut label = "Learn".to_owned();
                if let Some(deadline) = f.deadline {
                    let left = ((deadline - now_ms()) / 1000.).ceil().max(0.);
                    label = format!("Learn ({left:.0}s)");
                    learn = left == 0.;
                    ctx.request_repaint_after(Duration::from_millis(250));
                }
                ui.horizontal(|ui| {
                    learn |= ui.button(label).clicked();
                    skip = ui.button("Only this message").clicked();
                    if ui.link("Rules").clicked() {
                        self.manage = true;
                        f.deadline = None;
                    }
                });
            });
        if !open || skip {
            self.prompt = None;
        } else if learn && let Some(f) = self.prompt.take() {
            self.enqueue(app, f);
        }
    }

    fn enqueue(&mut self, app: &mut MailApp, f: Feedback) {
        if !f.lesson.current(app) {
            return;
        }
        if !f.sender_only && f.lesson.rule.terms.len() < 2 {
            app.status("Importance changed for this message only. Too few distinctive words.");
        } else if self.queued.len() >= 8 {
            app.status("Only this message changed. Finish pending lessons before teaching more.");
        } else {
            self.queued.push_back(f);
        }
    }
    fn finish(app: &mut MailApp, f: &Feedback, answer: Option<&str>) {
        if f.lesson.current(app) {
            let rule = f.lesson.compile(answer, &f.why, f.sender_only);
            if app.session.mailbox.learned_importance.teach(rule) {
                app.session.mailbox_changed();
                app.status("Importance rule saved. Right-click Important to review it.");
            }
        }
    }
    fn train(&mut self, app: &mut MailApp, ctx: &egui::Context) {
        if let Some(w) = &self.working {
            if w.feedback.lesson.current(app) {
                let answer = match w.response.try_recv() {
                    Ok(a) => a,
                    Err(mpsc::TryRecvError::Empty) => return,
                    Err(_) => None,
                };
                Self::finish(app, &w.feedback, answer.as_deref());
            }
            self.working = None;
        }
        while let Some(f) = self.queued.pop_front() {
            if !f.lesson.current(app) {
                continue;
            }
            let Some(messages) = f.lesson.prompt(&f.why) else {
                Self::finish(app, &f, None);
                continue;
            };
            let (tx, response) = mpsc::channel();
            let stop = Arc::new(AtomicBool::new(false));
            self.working = Some(Request { feedback: f, stop: stop.clone(), response });
            let ctx = ctx.clone();
            wasm_bindgen_futures::spawn_local(async move {
                let answer = crate::assistant::complete(&ctx, messages, stop).await.ok();
                let _ = tx.send(answer);
                ctx.request_repaint();
            });
            break;
        }
    }

    fn rules(&mut self, app: &mut MailApp, ctx: &egui::Context) {
        if !self.manage {
            return;
        }
        let mut remove = None;
        egui::Window::new("Learned importance rules").open(&mut self.manage).default_width(395.).vscroll(true).show(ctx, |ui| {
            ui.label("Topic matches take priority over sender rules. Newer feedback breaks ties. Removing a rule leaves existing stars in place.");
            let rules = &app.session.mailbox.learned_importance.rules;
            if rules.is_empty() {
                ui.weak("Star a message to teach a rule. Remove a star to teach an exception.");
            }
            for rule in rules {
                ui.separator();
                ui.push_id(rule.message, |ui| {
                    ui.horizontal(|ui| {
                        ui.strong(if rule.important { "Mark important" } else { "Keep unmarked" });
                        if ui.small_button("Remove").clicked() {
                            remove = Some(rule.message);
                        }
                    });
                    ui.label(&rule.sender);
                    if !rule.sender_only {
                        ui.weak(format!("Topic · {}", rule.terms.join(", ")));
                    }
                    ui.label(&rule.reason);
                    if ui
                        .small_button("Test on loaded mail")
                        .on_hover_text("Check up to 40 other messages from this sender locally. No changes or AI calls.")
                        .clicked()
                    {
                        let (matched, checked, conflicts) = super::sample(app, rule);
                        self.preview = Some((rule.message, app.session.rev(), matched, checked, conflicts));
                    }
                    if let Some((id, rev, matched, checked, conflicts)) = self.preview
                        && id == rule.message
                        && rev == app.session.rev()
                    {
                        if checked == 0 {
                            ui.weak("No other eligible mail from this sender is loaded.");
                        } else {
                            ui.label(format!("Matches {matched} of {checked} samples from this sender."));
                            if conflicts > 0 {
                                ui.label(format!("Disagrees with {conflicts} of your manual decisions. Your choices take priority."));
                            }
                        }
                    }
                });
            }
        });
        if let Some(id) = remove {
            app.session.mailbox.learned_importance.rules.retain(|r| r.message != id);
            app.session.mailbox_changed();
        }
    }
}
