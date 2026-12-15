// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! MailCraft in the browser.
//!
//! Runs the same [`mailcraft_ui_egui::MailApp`] as the desktop app through eframe's web runner
//! (wgpu: WebGPU where available, WebGL2 otherwise). Build with `trunk build --release` from this
//! directory (output in `dist/web`).
//!
//! Gmail uses a Go mirror and IMAP/SMTP tunnels. JMAP
//! accounts over `fetch` (`jmap.rs`) rather than sockets, their servers' news heard on their event
//! source (`push.rs`), and no TCP control channel; the mailbox lives in encrypted SQLite; Open, Import and Attach use the browser's file picker (bytes arrive through
//! `Services::inbox`); Save and the exports download.
//! URL flags: `?webgl` forces WebGL2; `?sample` starts from the sample mailbox; `?empty` from an
//! empty one; neither of those ever writes the mailbox kept in this browser. Without a flag the
//! mailbox kept in this browser opens, or the first time the sample (an empty mailbox when the page
//! names JMAP accounts of its own).
#![deny(clippy::unwrap_used, clippy::expect_used, clippy::panic, clippy::unimplemented, clippy::todo, clippy::unreachable)]

mod ai_privacy;
#[cfg(any(target_arch = "wasm32", test))]
mod author_end;
mod changes;
mod gmail_trash;
#[cfg(test)]
mod gmail_trash_tests;
mod history_plan;
#[cfg(any(target_arch = "wasm32", test))]
mod importance_match;
#[cfg(any(target_arch = "wasm32", test))]
mod importance_topics;
mod jmap_rules;
#[cfg(test)]
mod jmap_rules_tests;
mod keep;
#[cfg(test)]
mod keep_tests;
#[cfg(any(target_arch = "wasm32", test))]
mod learned_importance;
#[cfg(test)]
mod learned_importance_tests;
mod page;
#[cfg(test)]
mod page_tests;
mod redact_addresses;
#[cfg(any(target_arch = "wasm32", test))]
mod smart_context;
#[cfg(target_arch = "wasm32")]
mod smart_tools;
#[cfg(target_arch = "wasm32")]
mod smart_ui;
mod translation;
#[cfg(test)]
mod translation_tests;

#[cfg(target_arch = "wasm32")]
mod assistant;
#[cfg(target_arch = "wasm32")]
mod awake;
#[cfg(target_arch = "wasm32")]
mod cache_events;
#[cfg(target_arch = "wasm32")]
mod category_wizard;
#[cfg(target_arch = "wasm32")]
mod fetch;
#[cfg(target_arch = "wasm32")]
mod jmap;
#[cfg(target_arch = "wasm32")]
mod list_summaries;
#[cfg(target_arch = "wasm32")]
mod live_inbox;
#[cfg(target_arch = "wasm32")]
mod mirror;
#[cfg(target_arch = "wasm32")]
mod neural;
#[cfg(target_arch = "wasm32")]
mod neural_ui;
#[cfg(target_arch = "wasm32")]
mod push;
#[cfg(target_arch = "wasm32")]
mod relay;
#[cfg(target_arch = "wasm32")]
mod rewrite;
#[cfg(target_arch = "wasm32")]
mod screen_lock;
#[cfg(target_arch = "wasm32")]
mod server_files;
#[cfg(target_arch = "wasm32")]
mod snapshot;
#[cfg(target_arch = "wasm32")]
mod spam;
#[cfg(target_arch = "wasm32")]
mod storage;
#[cfg(target_arch = "wasm32")]
mod web;
#[cfg(target_arch = "wasm32")]
mod wire;

#[cfg(target_arch = "wasm32")]
fn main() {
    web::start();
}

#[cfg(not(target_arch = "wasm32"))]
fn main() {
    eprintln!("mailcraft-web only runs in the browser: build it with `trunk build --release` in apps/mailcraft-web");
}
