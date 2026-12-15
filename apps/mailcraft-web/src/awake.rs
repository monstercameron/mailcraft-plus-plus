// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Per-tab opt-in. Never persist a decision to leave a mailbox unlocked.
use std::cell::{Cell, RefCell};
use wasm_bindgen::{JsCast, JsValue};
use wasm_bindgen_futures::{JsFuture, spawn_local};

thread_local! {
    static ENABLED: Cell<bool> = const { Cell::new(false) };
    static GENERATION: Cell<u64> = const { Cell::new(0) };
    static SENTINEL: RefCell<Option<JsValue>> = const { RefCell::new(None) };
    static REQUESTED: Cell<bool> = const { Cell::new(false) };
    static LIMITED: Cell<bool> = const { Cell::new(false) };
}

pub fn enabled() -> bool {
    ENABLED.get()
}

// The typed web-sys bindings still require unstable APIs. Feature-detect
// instead, including browsers where policy or low power denies the request.
fn method(object: &JsValue, name: &str) -> Option<js_sys::Function> {
    js_sys::Reflect::get(object, &name.into()).ok()?.dyn_into().ok()
}

fn release(sentinel: JsValue) {
    if let Some(promise) = method(&sentinel, "release").and_then(|f| f.call0(&sentinel).ok()).and_then(|v| v.dyn_into::<js_sys::Promise>().ok()) {
        spawn_local(async move {
            let _ = JsFuture::from(promise).await;
        });
    }
}

pub fn pause() {
    GENERATION.set(GENERATION.get().wrapping_add(1));
    REQUESTED.set(false);
    LIMITED.set(false);
    if let Some(lock) = SENTINEL.take() {
        release(lock);
    }
}

pub fn stop() {
    ENABLED.set(false);
    pause();
}

fn released(lock: &JsValue) -> bool {
    js_sys::Reflect::get(lock, &"released".into()).ok().and_then(|v| v.as_bool()).unwrap_or(true)
}

pub fn tick() {
    if SENTINEL.with_borrow(|s| s.as_ref().is_some_and(released)) {
        SENTINEL.set(None);
        LIMITED.set(true);
        crate::screen_lock::repaint();
    }
}

pub fn resume() {
    if !enabled() || REQUESTED.get() || SENTINEL.with_borrow(Option::is_some) || !crate::screen_lock::active() {
        return;
    }
    let generation = GENERATION.get();
    REQUESTED.set(true);
    let promise = web_sys::window()
        .and_then(|w| js_sys::Reflect::get(&w.navigator(), &"wakeLock".into()).ok())
        .and_then(|api| method(&api, "request")?.call1(&api, &"screen".into()).ok())
        .and_then(|v| v.dyn_into::<js_sys::Promise>().ok());
    spawn_local(async move {
        let lock = match promise {
            Some(p) => JsFuture::from(p).await.ok(),
            None => None,
        };
        if generation != GENERATION.get() || !crate::screen_lock::active() || !enabled() {
            if let Some(lock) = lock {
                release(lock);
            }
            return;
        }
        REQUESTED.set(false);
        LIMITED.set(lock.as_ref().is_none_or(released));
        SENTINEL.set(lock.filter(|v| !released(v)));
        crate::screen_lock::repaint();
    });
}

pub fn action(ctx: &egui::Context, app: &mut mailcraft_ui_egui::MailApp) {
    if ctx.data_mut(|d| d.remove_temp::<bool>(egui::Id::unique("toggle-awake"))).is_some() && crate::screen_lock::active() {
        if enabled() {
            stop();
            app.status("Stay awake off. Normal screen and idle settings apply.");
        } else {
            ENABLED.set(true);
            resume();
            app.status("Stay awake on. Mail stays unlocked while visible until this session expires.");
        }
        ctx.request_repaint();
    }
    let state = (enabled(), LIMITED.get());
    let key = egui::Id::unique("awake-state");
    if ctx.data(|d| d.get_temp::<(bool, bool)>(key)) != Some(state) {
        ctx.data_mut(|d| d.insert_temp(key, state));
        ctx.request_repaint();
    }
}
