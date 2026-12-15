// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Push-only progress channel. Coalesce status while the browser is backgrounded.
use super::mirror::Status;
use std::{cell::Cell, rc::Rc};
use wasm_bindgen::{JsCast, closure::Closure};
use web_sys::{MessageEvent, WebSocket};

pub struct Feed {
    socket: WebSocket,
    latest: Rc<Cell<Option<Status>>>,
    closed: Rc<Cell<bool>>,
    last: f64,
    pub ready: bool,
    _message: Closure<dyn FnMut(MessageEvent)>,
    _close: Closure<dyn FnMut(web_sys::Event)>,
}
impl Feed {
    pub fn open(ctx: &egui::Context, now: f64) -> Option<Self> {
        let origin = web_sys::window()?.location().origin().ok()?;
        let socket = WebSocket::new(&(origin.replacen("http", "ws", 1) + "/tunnel/events")).ok()?;
        let latest = Rc::new(Cell::new(None));
        let closed = Rc::new(Cell::new(false));
        let inbox = latest.clone();
        let failed = closed.clone();
        let wake = ctx.clone();
        let message = Closure::new(move |event: MessageEvent| {
            if let Some(status) = event.data().as_string().filter(|s| s.len() <= 4096).and_then(|s| serde_json::from_str::<Status>(&s).ok()) {
                inbox.set(Some(status));
            } else {
                failed.set(true);
            }
            wake.request_repaint();
        });
        let failed = closed.clone();
        let wake = ctx.clone();
        let close = Closure::new(move |_: web_sys::Event| {
            failed.set(true);
            wake.request_repaint();
        });
        socket.set_onmessage(Some(message.as_ref().unchecked_ref()));
        socket.set_onclose(Some(close.as_ref().unchecked_ref()));
        socket.set_onerror(Some(close.as_ref().unchecked_ref()));
        Some(Self { socket, last: now, latest, closed, ready: false, _message: message, _close: close })
    }
    pub fn take(&mut self, now: f64) -> Option<Status> {
        let value = self.latest.take();
        if value.is_some() {
            self.last = now;
            self.ready = true;
        }
        value
    }
    pub fn disconnected(&self, now: f64) -> bool {
        self.closed.get() || crate::live_inbox::stale(now, self.last, self.ready)
    }
}
impl Drop for Feed {
    fn drop(&mut self) {
        self.socket.set_onmessage(None);
        self.socket.set_onerror(None);
        self.socket.set_onclose(None);
        let _ = self.socket.close();
    }
}
