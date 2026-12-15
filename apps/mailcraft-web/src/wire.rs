// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! A bounded binary WebSocket byte stream. No text decoding until an IMAP or SMTP line ends.
use futures_channel::mpsc::{self, Receiver};
use futures_util::StreamExt;
use std::cell::RefCell;
use std::rc::Rc;
use wasm_bindgen::{JsCast, closure::Closure};
use web_sys::{BinaryType, MessageEvent, WebSocket};

pub type Result<T> = std::result::Result<T, &'static str>;
const LOST: &str = "Mail connection interrupted. Check the relay and reconnect.";
const LIMIT: &str = "Mail response exceeded the browser limit.";
const TIMED_OUT: &str = "The mail server took too long to reply.";
const MAX_LINE: usize = 128 * 1024;
type Event = Closure<dyn FnMut(web_sys::Event)>;

pub struct Wire {
    socket: WebSocket,
    rx: Receiver<Vec<u8>>,
    chunk: Vec<u8>,
    pos: usize,
    bytes: usize,
    _message: Closure<dyn FnMut(MessageEvent)>,
    _closed: Event,
    _timeout: Closure<dyn FnMut()>,
}

impl Drop for Wire {
    fn drop(&mut self) {
        self.socket.set_onmessage(None);
        self.socket.set_onclose(None);
        self.socket.set_onerror(None);
        let _ = self.socket.close();
    }
}

impl Wire {
    // IMAP and SMTP both greet first. The first read also awaits the upgrade.
    pub fn connect(path: &str) -> Result<Self> {
        let w = web_sys::window().ok_or(LOST)?;
        let origin = w.location().origin().map_err(|_| LOST)?;
        let url = origin.replacen("http", "ws", 1) + path;
        let socket = WebSocket::new(&url).map_err(|_| LOST)?;
        socket.set_binary_type(BinaryType::Arraybuffer);
        let (tx, rx) = mpsc::channel(128);
        let tx = Rc::new(RefCell::new(tx));
        let sender = tx.clone();
        let message = Closure::new(move |event: MessageEvent| {
            let Ok(mut tx) = sender.try_borrow_mut() else { return };
            let data = event.data();
            if !data.is_instance_of::<js_sys::ArrayBuffer>() {
                tx.close_channel();
                return;
            }
            let buf = js_sys::Uint8Array::new(&data);
            if buf.length() > 131_072 || tx.try_send(buf.to_vec()).is_err() {
                tx.close_channel();
            }
        });
        let finish = tx.clone();
        let closed = Closure::new(move |_: web_sys::Event| {
            if let Ok(mut t) = finish.try_borrow_mut() {
                t.close_channel();
            }
        });
        let timeout = Closure::new(move || {
            if let Ok(mut t) = tx.try_borrow_mut() {
                let _ = t.try_send(vec![]);
                t.close_channel();
            }
        });
        socket.set_onmessage(Some(message.as_ref().unchecked_ref()));
        socket.set_onerror(Some(closed.as_ref().unchecked_ref()));
        socket.set_onclose(Some(closed.as_ref().unchecked_ref()));
        Ok(Self { socket, rx, chunk: Vec::new(), pos: 0, bytes: 0, _message: message, _closed: closed, _timeout: timeout })
    }
    pub fn write(&self, buf: &[u8]) -> Result<()> {
        if self.socket.ready_state() != WebSocket::OPEN || self.socket.buffered_amount() > 16 << 20 {
            return Err(LOST);
        }
        for chunk in buf.chunks(64 * 1024) {
            self.socket.send_with_u8_array(chunk).map_err(|_| LOST)?;
        }
        Ok(())
    }
    pub fn command(&self, line: &str) -> Result<()> {
        if line.len() > 16384 || line.contains(['\r', '\n', '\0']) {
            return Err("Invalid mail command");
        }
        self.write(format!("{line}\r\n").as_bytes())
    }
    async fn refill(&mut self) -> Result<()> {
        if self.pos < self.chunk.len() {
            return Ok(());
        }
        let w = web_sys::window().ok_or(LOST)?;
        let timer = w.set_timeout_with_callback_and_timeout_and_arguments_0(self._timeout.as_ref().unchecked_ref(), 30_000).map_err(|_| LOST)?;
        let data = self.rx.next().await;
        w.clear_timeout_with_handle(timer);
        self.chunk = data.ok_or(LOST)?;
        if self.chunk.is_empty() {
            return Err(TIMED_OUT);
        }
        self.pos = 0;
        self.bytes = self.bytes.saturating_add(self.chunk.len());
        if self.bytes > 32 << 20 {
            return Err(LIMIT);
        }
        Ok(())
    }
    pub async fn line(&mut self) -> Result<Vec<u8>> {
        let mut out = Vec::new();
        loop {
            self.refill().await?;
            let slice = self.chunk.get(self.pos..).ok_or(LOST)?;
            let n = slice.iter().position(|b| *b == b'\n').map_or(slice.len(), |i| i + 1);
            if out.len() + n > MAX_LINE {
                return Err(LIMIT);
            }
            out.extend_from_slice(slice.get(..n).ok_or(LOST)?);
            self.pos += n;
            if out.last() == Some(&b'\n') {
                if !out.ends_with(b"\r\n") {
                    return Err("Malformed mail server reply");
                }
                out.truncate(out.len().saturating_sub(2));
                return Ok(out);
            }
        }
    }
    pub async fn take(&mut self, n: usize) -> Result<Vec<u8>> {
        if n > 8 << 20 {
            return Err(LIMIT);
        }
        let mut out = Vec::with_capacity(n);
        while out.len() < n {
            self.refill().await?;
            let size = (n - out.len()).min(self.chunk.len().saturating_sub(self.pos));
            out.extend_from_slice(self.chunk.get(self.pos..self.pos + size).ok_or(LOST)?);
            self.pos += size;
        }
        Ok(out)
    }
}
