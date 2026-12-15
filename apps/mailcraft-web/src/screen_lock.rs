// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! The server owns sessions. A covered dirty editor is retained only until
//! the owner authenticates again. A clean lock drops the whole WebAssembly page.
use serde::Deserialize;
use std::cell::{Cell, RefCell};
use wasm_bindgen::{JsCast, closure::Closure};
use wasm_bindgen_futures::{JsFuture, spawn_local};
use web_sys::{Element, Event, EventTarget, Headers, HtmlInputElement, RequestInit, Response};

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Status {
    lockable: bool,
    #[serde(default)]
    session_id: String,
    #[serde(default)]
    idle_remaining_seconds: u32,
    #[serde(default)]
    idle_seconds: u32,
    #[serde(default)]
    absolute_remaining_seconds: u32,
}

thread_local! {
    static SESSION: RefCell<Option<Status>> = const { RefCell::new(None) };
    static REFRESH: Cell<bool> = const { Cell::new(false) };
    static WAITING: Cell<bool> = const { Cell::new(false) };
    static HARD_STOP:Cell<f64>=const {Cell::new(0.)};
    static DEADLINE: Cell<f64> = const { Cell::new(0.) };
    static NEXT_CHECK: Cell<f64> = const { Cell::new(0.) };
    static NEXT_TOUCH: Cell<f64> = const { Cell::new(0.) };
    static COVERED: Cell<bool> = const { Cell::new(false) };
    static LOCKED: Cell<bool> = const { Cell::new(false) };
    static REVOKING: Cell<bool> = const { Cell::new(false) };
    static RETRY_AT:Cell<f64>=const {Cell::new(0.)};
    static REVOCATION_DUE: Cell<bool> = const { Cell::new(false) };
    static AUTHORIZING: Cell<bool> = const { Cell::new(false) };
    static GENERATION: Cell<u64> = const { Cell::new(0) };
    static REPAINT: RefCell<Option<egui::Context>> = const { RefCell::new(None) };
}

fn element(id: &str) -> Option<Element> {
    web_sys::window()?.document()?.get_element_by_id(id)
}
fn input() -> Option<HtmlInputElement> {
    element("mailcraft_secret")?.dyn_into().ok()
}
fn visible() -> bool {
    web_sys::window().and_then(|w| w.document()).is_some_and(|d| !d.hidden())
}
fn now() -> f64 {
    js_sys::Date::now()
}
fn protected() -> bool {
    SESSION.with_borrow(|s| s.is_some())
}
pub fn covered() -> bool {
    COVERED.get()
}

pub fn active() -> bool {
    visible() && !covered() && !LOCKED.get()
}

pub fn repaint() {
    REPAINT.with_borrow(|r| {
        if let Some(ctx) = r {
            ctx.request_repaint()
        }
    });
}

pub fn take_refresh() -> bool {
    REFRESH.replace(false)
}

fn hidden(id: &str, hide: bool) {
    if let Some(el) = element(id) {
        let _ = if hide { el.set_attribute("hidden", "") } else { el.remove_attribute("hidden") };
    }
}
fn shield(text: &str, unlock: bool) {
    crate::awake::pause();
    COVERED.set(true);
    if let Some(el) = element("mailcraft_workspace") {
        let _ = el.set_attribute("inert", "");
    }
    if let Some(el) = element("mailcraft_lock_message") {
        el.set_text_content(Some(text));
    }
    hidden("mailcraft_shield", false);
    hidden("mailcraft_unlock", !unlock);
    if unlock
        && visible()
        && let Some(field) = input()
    {
        let _ = field.focus();
    }
}
fn reveal() {
    if !visible() || LOCKED.get() {
        return;
    }
    if let Some(el) = element("mailcraft_workspace") {
        let _ = el.remove_attribute("inert");
    }
    hidden("mailcraft_shield", true);
    COVERED.set(false);
    crate::awake::resume();
    repaint();
}
fn next_generation() -> u64 {
    let next = GENERATION.get().wrapping_add(1);
    GENERATION.set(next);
    next
}

async fn request(path: &str, body: Option<String>) -> Result<(Response, crate::fetch::Watch), ()> {
    let w = web_sys::window().ok_or(())?;
    let timeout = crate::fetch::Watch::start(&w, Default::default(), Some(8000)).map_err(|_| ())?;
    let h = Headers::new().map_err(|_| ())?;
    h.set("X-Personal-Mail", "1").map_err(|_| ())?;
    if matches!(path, "/session/lock" | "/session/touch") {
        let id = SESSION.with_borrow(|s| s.as_ref().map(|v| v.session_id.clone())).ok_or(())?;
        h.set("X-Mail-Session", &id).map_err(|_| ())?;
    }
    let init = RequestInit::new();
    init.set_mode(web_sys::RequestMode::SameOrigin);
    init.set_cache(web_sys::RequestCache::NoStore);
    init.set_redirect(web_sys::RequestRedirect::Error);
    init.set_signal(Some(&timeout.controller.signal()));
    if let Some(payload) = body {
        init.set_method("POST");
        if !payload.is_empty() {
            h.set("Content-Type", "application/json").map_err(|_| ())?;
            init.set_body(&payload.into());
        }
    }
    init.set_headers(&h);
    let response = JsFuture::from(w.fetch_with_str_and_init(path, &init)).await.map_err(|_| ())?.dyn_into().map_err(|_| ())?;
    // Dropping the request guard cancels any unread body.
    Ok((response, timeout))
}

enum CheckError {
    Disconnected,
    Denied,
}
impl From<()> for CheckError {
    fn from(_: ()) -> Self {
        Self::Denied
    }
}
async fn status() -> Result<Status, CheckError> {
    let (r, _guard) = request("/session/status", None).await.map_err(|_| CheckError::Disconnected)?;
    if r.status() == 404 && local() {
        // Also work against a running pre-auth preview during local upgrades.
        return Ok(Status { lockable: false, session_id: String::new(), idle_remaining_seconds: 0, idle_seconds: 0, absolute_remaining_seconds: 0 });
    }
    if r.status() >= 500 || r.status() == 429 {
        return Err(CheckError::Disconnected);
    }
    if r.status() != 200 {
        return Err(CheckError::Denied);
    }
    let bytes = crate::fetch::body(&r, 2048).await.map_err(|_| ())?;
    let state: Status = serde_json::from_slice(&bytes).map_err(|_| ())?;
    if (state.lockable && (state.session_id.is_empty() || state.idle_seconds == 0)) || (!state.lockable && !local()) {
        return Err(CheckError::Denied);
    }
    Ok(state)
}
fn local() -> bool {
    let Some(w) = web_sys::window() else { return false };
    let loc = w.location();
    loc.protocol().as_deref() == Ok("http:")
        && loc
            .hostname()
            .ok()
            .is_some_and(|s| s == "localhost" || s.trim_matches(['[', ']']).parse::<std::net::IpAddr>().is_ok_and(|ip| ip.is_loopback()))
}
fn remember(s: Status) {
    WAITING.set(false);
    HARD_STOP.set(now() + 1000. * f64::from(s.absolute_remaining_seconds));
    DEADLINE.set((now() + 1000. * f64::from(s.idle_remaining_seconds.min(s.idle_seconds))).min(HARD_STOP.get()));
    NEXT_CHECK.set(now() + 30000.);
    NEXT_TOUCH.set(0.);
    SESSION.set(Some(s));
}

fn finish_lock() {
    REVOCATION_DUE.set(false);
    if crate::web::clean()
        && let Some(w) = web_sys::window()
        && w.location().replace("/").is_ok()
    {
        return;
    }
    shield("Mail locked. Unlock to continue your unsaved work in this tab.", true);
}

fn revoke() {
    if !REVOCATION_DUE.get() || REVOKING.replace(true) {
        return;
    }
    spawn_local(async {
        let result = request("/session/lock", Some(String::new())).await;
        REVOKING.set(false);
        match result.map(|(r, _)| r.status()) {
            Ok(204 | 401) => finish_lock(),
            Ok(409) => {
                REVOCATION_DUE.set(false);
                shield("Your session changed. Unlock to continue.", true);
            }
            _ => {
                RETRY_AT.set(now() + 5000.);
                shield("Mail is hidden. Waiting for the server to lock this session. Reconnect to continue.", false);
            }
        }
    });
}
fn lock() {
    if !protected() || LOCKED.replace(true) {
        return;
    }
    REFRESH.set(true);
    crate::awake::stop();
    next_generation();
    shield("Locking Personal Mail…", false);
    REVOCATION_DUE.set(true);
    // Notify sibling tabs immediately. The marker contains no credentials or mail.
    if let Some(store) = web_sys::window().and_then(|w| w.local_storage().ok().flatten()) {
        let _ = store.set_item("personal-mail.lock", &now().to_string());
    }
    revoke();
}
fn unlock() {
    if !LOCKED.get() || REVOCATION_DUE.get() || AUTHORIZING.get() {
        return;
    }
    let Some(field) = input() else { return };
    let value = field.value();
    field.set_value("");
    if value.is_empty() {
        return;
    }
    let code = element("mailcraft_code")
        .and_then(|v| v.dyn_into::<HtmlInputElement>().ok())
        .map(|v| {
            let code = v.value();
            v.set_value("");
            code
        })
        .unwrap_or_default();
    AUTHORIZING.set(true);
    shield("Unlocking…", false);
    spawn_local(async move {
        let body = serde_json::json!({"password":value,"code":code}).to_string();
        let result = request("/session/login", Some(body)).await;
        AUTHORIZING.set(false);
        match result.map(|(r, _)| r.status()) {
            Ok(204) => {
                hidden("mailcraft_second", true);
                if let Ok(s) = status().await
                    && s.lockable
                {
                    remember(s);
                    LOCKED.set(false);
                    crate::storage::retry();
                    reveal();
                } else {
                    shield("Could not verify the session. Please try again.", true);
                }
            }
            Ok(429) => shield("Too many attempts. Please wait before trying again.", true),
            Ok(428) => {
                hidden("mailcraft_second", false);
                shield("Enter your password and an authenticator or recovery code.", true);
            }
            Ok(401) => shield("Password or code did not match. Try again.", true),
            _ => shield("Could not reach the server. Reconnect and try again.", true),
        }
    });
}

// Changes to visibility never authenticate a session. A temporarily
// unreachable server keeps the mail covered until that same session is verified.
fn check() {
    if !protected() || LOCKED.get() || !visible() {
        return;
    }
    if now() >= HARD_STOP.get() {
        lock();
        return;
    }
    let generation = next_generation();
    WAITING.set(false);
    shield("Checking your session…", false);
    probe(generation, true);
}

fn probe(generation: u64, returning: bool) {
    spawn_local(async move {
        let result = status().await;
        if generation != GENERATION.get() || LOCKED.get() {
            return;
        }
        match result {
            Ok(s) if SESSION.with_borrow(|prior| prior.as_ref().is_some_and(|v| v.session_id == s.session_id)) => {
                if returning {
                    remember(s);
                    reveal();
                } else {
                    // Another visible tab can share this session. Never revoke
                    // it just because a different tab has an old idle deadline.
                    let until = now() + f64::from(s.idle_remaining_seconds) * 1000.;
                    DEADLINE.set(DEADLINE.get().max(until).min(HARD_STOP.get()));
                }
            }
            Err(CheckError::Disconnected) if now() < DEADLINE.get() => {
                WAITING.set(true);
                REFRESH.set(true);
                NEXT_CHECK.set(now() + 5_000.);
                shield("Mail hidden. Waiting to reconnect…", false);
            }
            _ => lock(),
        }
    });
}

fn activity(event: Event) {
    if event.is_trusted() {
        touch();
    }
}

fn touch() {
    if !protected() || !active() {
        return;
    }
    let at = now();
    if at >= DEADLINE.get() {
        check();
        return;
    }
    if at < NEXT_TOUCH.get() {
        return;
    }
    NEXT_TOUCH.set(at + 15000.);
    let generation = GENERATION.get();
    spawn_local(async move {
        let result = request("/session/touch", Some(String::new())).await;
        if generation != GENERATION.get() || LOCKED.get() {
            return;
        }
        if result.is_ok_and(|(r, _)| r.status() == 204) {
            if let Some(ttl) = SESSION.with_borrow(|s| s.as_ref().map(|v| v.idle_seconds)) {
                DEADLINE.set((at + f64::from(ttl) * 1000.).min(HARD_STOP.get()));
            }
        } else {
            check();
        }
    });
}
fn listen(target: &EventTarget, name: &str, callback: impl FnMut(Event) + 'static) -> Result<(), ()> {
    let cb = Closure::<dyn FnMut(Event)>::new(callback);
    target.add_event_listener_with_callback(name, cb.as_ref().unchecked_ref()).map_err(|_| ())?;
    cb.forget();
    Ok(())
}

fn suspend() {
    REFRESH.set(true);
    if !protected() {
        crate::awake::pause();
    } else if !LOCKED.get() {
        shield("Checking your session…", false);
    }
}

fn resume() {
    REFRESH.set(true);
    if !visible() || LOCKED.get() {
        return;
    }
    if protected() {
        check();
    } else {
        crate::awake::resume();
        repaint();
    }
}

pub async fn install() -> Result<(), ()> {
    let w = web_sys::window().ok_or(())?;
    let doc = w.document().ok_or(())?;
    let s = status().await.map_err(|_| ())?;
    listen(&doc, "visibilitychange", |_| {
        if visible() {
            resume();
        } else {
            suspend();
        }
    })?;
    listen(&doc, "freeze", |_| suspend())?;
    listen(&doc, "resume", |_| resume())?;
    listen(&w, "pagehide", |_| suspend())?;
    listen(&w, "pageshow", |_| {
        if covered() || REFRESH.get() {
            resume();
        }
    })?;
    listen(&w, "online", |_| {
        revoke();
        resume();
    })?;
    if !s.lockable {
        return Ok(());
    }
    remember(s);
    let form = element("mailcraft_unlock").ok_or(())?;
    listen(&form, "submit", |e| {
        e.prevent_default();
        unlock();
    })?;
    if let Some(button) = element("mailcraft_passkey") {
        listen(&button, "click", |_| {
            if !LOCKED.get() || REVOCATION_DUE.get() || AUTHORIZING.replace(true) {
                return;
            }
            if let Some(field) = input() {
                field.set_value("");
            }
            if let Some(field) = element("mailcraft_code").and_then(|e| e.dyn_into::<HtmlInputElement>().ok()) {
                field.set_value("");
            }
            shield("Waiting for your passkey...", false);
            spawn_local(async {
                let future = js_sys::Reflect::get(&js_sys::global(), &"mailPasskeySignIn".into())
                    .ok()
                    .and_then(|v| v.dyn_into::<js_sys::Function>().ok())
                    .and_then(|f| f.call0(&js_sys::global()).ok())
                    .and_then(|p| p.dyn_into::<js_sys::Promise>().ok());
                if let Some(p) = future
                    && JsFuture::from(p).await.is_ok()
                    && let Ok(s) = status().await
                    && s.lockable
                {
                    remember(s);
                    AUTHORIZING.set(false);
                    LOCKED.set(false);
                    hidden("mailcraft_second", true);
                    crate::storage::retry();
                    reveal();
                } else {
                    AUTHORIZING.set(false);
                    shield("Passkey unavailable. Try again or use your password.", true);
                }
            });
        })?;
    }
    // eframe listens on document for keyboard and clipboard events.
    for name in ["keydown", "keyup", "paste", "copy", "cut", "input"] {
        listen(&form, name, |e| e.stop_propagation())?;
    }
    for name in ["pointerdown", "keydown", "wheel", "touchstart"] {
        listen(&doc, name, activity)?
    }
    listen(&w, "focus", |_| {
        if visible() && !covered() {
            check()
        }
    })?;
    listen(&w, "storage", |e| {
        if let Ok(s) = e.dyn_into::<web_sys::StorageEvent>()
            && s.key().as_deref() == Some("personal-mail.lock")
            && !LOCKED.replace(true)
        {
            REFRESH.set(true);
            crate::awake::stop();
            next_generation();
            shield("Locking Personal Mail…", false);
            REVOCATION_DUE.set(true);
            revoke();
        }
    })?;
    let tick = Closure::<dyn FnMut()>::new(|| {
        if REVOCATION_DUE.get() && now() >= RETRY_AT.get() {
            revoke();
        }
        if LOCKED.get() {
            return;
        }
        let at = now();
        if at >= HARD_STOP.get() || (WAITING.get() && at >= DEADLINE.get()) {
            lock();
        } else if visible() && WAITING.get() && at >= NEXT_CHECK.get() {
            check();
        } else if active() {
            crate::awake::tick();
            if at >= DEADLINE.get() {
                check();
                return;
            }
            // Only this tab's explicit, visible opt-in renews without input.
            // Never send a touch from a sync callback, a hidden page or a lock screen.
            if crate::awake::enabled()
                && SESSION
                    .with_borrow(|s| s.as_ref().is_some_and(|s| crate::live_inbox::renewal_due(at, DEADLINE.get(), HARD_STOP.get(), s.idle_seconds)))
            {
                touch();
            }
            if at >= NEXT_CHECK.get() {
                NEXT_CHECK.set(at + 30000.);
                probe(GENERATION.get(), false);
            }
        }
    });
    w.set_interval_with_callback_and_timeout_and_arguments_0(tick.as_ref().unchecked_ref(), 1000).map_err(|_| ())?;
    tick.forget();
    if !visible() {
        shield("Checking your session…", false)
    }
    Ok(())
}

pub fn action(ctx: &egui::Context, app: &mut mailcraft_ui_egui::MailApp) {
    REPAINT.with_borrow_mut(|r| {
        r.get_or_insert_with(|| ctx.clone());
    });
    if !protected() && crate::awake::enabled() && active() {
        crate::awake::tick();
        ctx.request_repaint_after(std::time::Duration::from_secs(5));
    }
    crate::awake::action(ctx, app);
    if ctx.data_mut(|d| d.remove_temp::<bool>(egui::Id::unique("personal-security"))).is_some() {
        if protected()
            && let Some(w) = web_sys::window()
        {
            let _ = w.open_with_url_and_target_and_features("/security", "_blank", "noopener,noreferrer");
        } else {
            app.status("Enable owner sign-in to manage security settings.");
        }
    }
    if ctx.data_mut(|d| d.remove_temp::<bool>(egui::Id::unique("personal-lock"))).is_some() {
        if protected() {
            lock()
        } else {
            app.status("Set RELAY_PASSWORD on the Go server and restart it to enable locking.");
        }
    }
}

pub fn startup_error() {
    crate::awake::stop();
    shield("Personal Mail stopped unexpectedly. Reload this page to reconnect.", false);
}
