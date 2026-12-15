// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Keep attachments at the relay. Only the manifest enters WASM. Downloads
//! use a normal same-origin browser navigation to a session-protected URL.
#[path = "attachment_search.rs"]
mod attachment_search;

use crate::mirror;
use attachment_search::{AttachmentView, MAX_QUERY_CHARS, SortOrder};
use mailcraft_ui_egui::MailApp;
use serde::Deserialize;
use serde_json::json;
use std::sync::{
    Arc,
    atomic::{AtomicBool, Ordering},
    mpsc,
};

#[derive(Deserialize)]
struct File {
    #[serde(rename = "Name")]
    name: String,
    #[serde(rename = "Size")]
    size: u64,
    #[serde(rename = "URL")]
    url: String,
}
#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
struct Manifest {
    used: u64,
    limit: u64,
    files: Option<Vec<File>>,
}
fn bytes(n: u64) -> String {
    if n >= 1_000_000_000 {
        format!("{:.2} GB", n as f64 / 1e9)
    } else if n >= 1_000_000 {
        format!("{:.2} MB", n as f64 / 1e6)
    } else if n >= 1000 {
        format!("{:.1} KB", n as f64 / 1000.)
    } else {
        format!("{n} B")
    }
}
fn save(url: &str) -> Option<()> {
    let id = url.strip_prefix("/download/")?;
    if id.len() != 64 || !id.bytes().all(|x| x.is_ascii_hexdigit() && !x.is_ascii_uppercase()) {
        return None;
    }
    use wasm_bindgen::JsCast;
    let doc = web_sys::window()?.document()?;
    let a: web_sys::HtmlAnchorElement = doc.create_element("a").ok()?.dyn_into().ok()?;
    a.set_href(url);
    a.set_download("");
    doc.body()?.append_child(&a).ok()?;
    a.click();
    a.remove();
    Some(())
}
#[derive(Default)]
pub struct ServerFiles {
    target: Option<(u64, u64)>,
    rx: Option<mpsc::Receiver<Result<Manifest, &'static str>>>,
    manifest: Option<Manifest>,
    view: AttachmentView,
    note: Option<&'static str>,
    cancel: Arc<AtomicBool>,
}
impl ServerFiles {
    fn close(&mut self) {
        self.cancel.store(true, Ordering::Relaxed);
        self.view.reset();
        *self = Self::default();
    }
    pub fn ui(&mut self, app: &MailApp, ctx: &egui::Context) {
        if let Some(id) = ctx.data_mut(|d| d.remove_temp::<u64>(egui::Id::unique("mail-server-files"))) {
            self.close();
            let Some(m) = app.session.reading_message().filter(|m| m.id == id && !m.draft && !m.parts_sealed && !m.parts_removed) else { return };
            let mb = &app.session.mailbox;
            let Some(account) = mb.account(m.account) else { return };
            let Some(key) = mb.imap_key(m).filter(|k| k.remote.eq_ignore_ascii_case("INBOX")) else { return };
            self.target = Some((app.session.openings(), id));
            let data = json!({"Email":account.email,"Validity":key.uid_validity,"UID":key.uid});
            let stop = self.cancel.clone();
            let (tx, rx) = mpsc::channel();
            self.rx = Some(rx);
            let wake = ctx.clone();
            wasm_bindgen_futures::spawn_local(async move {
                let result = mirror::request("/store/gmail-attachments", Some(data), stop, 1 << 20)
                    .await
                    .and_then(|b| serde_json::from_slice(&b).map_err(|_| "Unable to read the attachment list."));
                let _ = tx.send(result);
                wake.request_repaint();
            });
        }
        let Some((opening, id)) = self.target else { return };
        if opening != app.session.openings() || app.session.reading() != Some(id) {
            self.close();
            return;
        }
        if let Some(result) = self.rx.as_ref().map(mpsc::Receiver::try_recv) {
            match result {
                Ok(answer) => {
                    self.rx = None;
                    match answer {
                        Ok(data) => {
                            let files = data.files.as_deref().unwrap_or_default();
                            self.view.load(files.iter().map(|file| (file.name.as_str(), file.size)));
                            self.manifest = Some(data);
                        }
                        Err(e) => self.note = Some(e),
                    }
                }
                Err(mpsc::TryRecvError::Empty) => {}
                Err(_) => {
                    self.rx = None;
                    self.note = Some("Could not retrieve the list. Try again.")
                }
            }
        }
        let mut open = true;
        egui::Window::new("Server attachments").id(egui::Id::unique("server-files-dialog")).default_width(430.).open(&mut open).vscroll(true).show(
            ctx,
            |ui| {
                ui.spacing_mut().item_spacing.y = 7.;
                if self.rx.is_some() {
                    ui.horizontal(|ui| {
                        ui.spinner();
                        ui.weak("Loading attachment details…");
                    });
                }
                if let Some(data) = &self.manifest {
                    let files = data.files.as_deref().unwrap_or_default();
                    if files.is_empty() {
                        ui.label("No attached files found.");
                    } else {
                        ui.horizontal(|ui| {
                            ui.add(
                                egui::TextEdit::singleline(self.view.query_mut())
                                    .hint_text("Search attachments…")
                                    .char_limit(MAX_QUERY_CHARS)
                                    .desired_width(185.),
                            );
                            if ui.add_enabled(self.view.has_query(), egui::Button::new("Clear")).clicked() {
                                self.view.clear_query();
                            }
                            let mut sort = self.view.sort();
                            egui::ComboBox::from_id_salt("server-files-sort").selected_text(sort.label()).width(135.).show_ui(ui, |ui| {
                                for order in SortOrder::ALL {
                                    ui.selectable_value(&mut sort, order, order.label());
                                }
                            });
                            self.view.set_sort(sort);
                        });
                        self.view.sync();
                        let summary = self.view.summary();
                        let size_text = if summary.matched_count == summary.total_count {
                            bytes(summary.matched_bytes)
                        } else {
                            format!("{} of {}", bytes(summary.matched_bytes), bytes(summary.total_bytes))
                        };
                        ui.weak(format!("Showing {} of {} · {size_text}", summary.matched_count, summary.total_count));
                        if summary.matched_count == 0 {
                            ui.label("No attachments match your search.");
                        }
                        for &idx in self.view.visible_indices() {
                            let Some(file) = files.get(idx) else {
                                continue;
                            };
                            ui.push_id(idx, |ui| {
                                ui.horizontal(|ui| {
                                    ui.add_sized([228., 22.], egui::Label::new(&file.name).truncate()).on_hover_text(&file.name);
                                    ui.weak(bytes(file.size));
                                    if ui.button("Download").clicked() && save(&file.url).is_none() {
                                        self.note = Some("Could not start the download.");
                                    }
                                });
                            });
                        }
                    }
                    ui.separator();
                    ui.weak(format!("Encrypted storage    {} of {} used", bytes(data.used), bytes(data.limit)));
                    ui.add(egui::ProgressBar::new(data.used as f32 / data.limit.max(1) as f32).desired_height(4.));
                }
                if let Some(note) = self.note {
                    ui.label(note);
                }
            },
        );
        if !open {
            self.close()
        }
    }
}
