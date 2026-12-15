// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Frame-scoped activity for message rows. Producers report only active work.
//! The host publishes one snapshot before drawing. No explicit cleanup is
//! required for completion, cancellation, a mailbox switch or a failed request.
use mailcraft_model::Id;
use std::{collections::BTreeMap, sync::Arc};

#[derive(Default)]
pub struct MessageActivity {
    tasks: BTreeMap<Id, Vec<&'static str>>,
}
impl MessageActivity {
    pub const GENERATING_SUMMARY: &'static str = "Generating summary";

    pub fn report(&mut self, message: Id, description: &'static str) {
        if message == 0 || description.is_empty() {
            return;
        }
        let distinct = self.tasks.entry(message).or_default();
        if !distinct.contains(&description) {
            distinct.push(description);
        }
    }

    pub fn publish(self, ctx: &egui::Context) {
        let key = egui::Id::unique("mail-row-activity");
        ctx.data_mut(|d| {
            if self.tasks.is_empty() {
                d.remove::<Arc<Self>>(key);
            } else {
                d.insert_temp(key, Arc::new(self));
            }
        });
    }

    /// Whether `description` is currently reported for `message`.
    pub fn has_task(ctx: &egui::Context, message: Id, description: &str) -> bool {
        if message == 0 || description.is_empty() {
            return false;
        }
        ctx.data(|d| d.get_temp::<Arc<Self>>(egui::Id::unique("mail-row-activity")))
            .is_some_and(|tasks| tasks.tasks.get(&message).is_some_and(|list| list.contains(&description)))
    }

    /// Whether an actual summary job is pending for `message`.
    pub fn is_generating_summary(ctx: &egui::Context, message: Id) -> bool {
        Self::has_task(ctx, message, Self::GENERATING_SUMMARY)
    }

    /// A conversation gets a single indicator and one line per distinct task.
    pub fn tooltip(ctx: &egui::Context, members: &[Id]) -> Option<String> {
        let tasks = ctx.data(|d| d.get_temp::<Arc<Self>>(egui::Id::unique("mail-row-activity")))?;
        let mut lines = Vec::new();
        for id in members {
            if let Some(descriptions) = tasks.tasks.get(id) {
                for &label in descriptions {
                    if !lines.contains(&label) {
                        lines.push(label);
                    }
                }
            }
        }
        (!lines.is_empty()).then(|| lines.join("\n"))
    }
}

pub(crate) fn paint(ui: &egui::Ui, key: (Id, u16), center: egui::Pos2, ink: egui::Color32, tooltip: String) -> bool {
    let bounds = egui::Rect::from_center_size(center, egui::vec2(14., 14.));
    crate::software::spinner_at(ui, bounds, Some(ink));
    ui.interact(bounds, ui.scope_id().with(("mail-row-spinner", key)), egui::Sense::hover()).on_hover_text(tooltip).hovered()
}
