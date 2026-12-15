// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Memory-only browser state. Retire the old cache after confirming encrypted server storage.
//! An edit cannot replace a revision we have never read.
use crate::fetch::Watch;
use std::{cell::RefCell, rc::Rc, sync::Arc};
use wasm_bindgen::JsCast;
use wasm_bindgen_futures::{JsFuture, spawn_local};
use web_sys::{Cache, Headers, RequestInit, Response};
type Result<T> = std::result::Result<T, &'static str>;
const LOCAL: &str = "Previous browser cache needs attention";
const BUSY: &str = "Server busy · retry save";
const OFFLINE: &str = "Server unavailable · keep this tab open";
pub(crate) const CONFLICT: &str = "Sync conflict · export this copy before switching devices";
const EMPTY: &str = "\"empty\"";
const MAIL: &str = "/store/mailbox";
const UI: &str = "/store/preferences";
type Text = Rc<str>;

#[derive(Default)]
struct Doc {
    rev: String,
    base: Option<Text>,
    value: Option<Text>,
    pushing: bool,
    missed: bool,
    problem: Option<&'static str>,
    dirty: bool,
    conflict: bool,
    cache_blocked: bool,
    loaded: bool,
}
thread_local! {
    static RECEIVE_ONLY:std::cell::Cell<bool>=const {std::cell::Cell::new(false)};
    static RELAY_LOGIN:std::cell::Cell<bool>=const {std::cell::Cell::new(false)};
    static GMAIL_API:std::cell::Cell<bool>=const {std::cell::Cell::new(false)};
    static TOTAL:std::cell::Cell<usize>=const {std::cell::Cell::new(0)};
    static RESCAN:RefCell<Option<Text>>=const {RefCell::new(None)};
    static MAILBOX:RefCell<Doc>=RefCell::new(Doc::default());
    static PREFS:RefCell<Doc>=RefCell::new(Doc::default());
}
type Slot = &'static std::thread::LocalKey<RefCell<Doc>>;
fn slot(path: &str) -> Slot {
    if path == MAIL { &MAILBOX } else { &PREFS }
}
pub fn relay_login() -> bool {
    RELAY_LOGIN.get() && (receive_only() || gmail_api())
}
pub fn gmail_api() -> bool {
    GMAIL_API.with(std::cell::Cell::get)
}
pub fn receive_only() -> bool {
    RECEIVE_ONLY.with(std::cell::Cell::get) && !gmail_api()
}
pub fn total() -> usize {
    TOTAL.with(std::cell::Cell::get)
}
pub fn take_rescan() -> Option<Rc<str>> {
    RESCAN.with_borrow_mut(Option::take)
}
pub fn mailbox_present() -> bool {
    MAILBOX.with_borrow(|d| d.value.is_some())
}
pub fn mailbox() -> Option<String> {
    MAILBOX.with_borrow(|d| d.value.as_deref().map(str::to_owned))
}
/// An out-of-date browser must not send provider requests using an old exclusion list.
pub(crate) fn guard_ai(headers: &Headers) -> Result<()> {
    PREFS.with_borrow(|p| {
        if !p.loaded || p.dirty || p.conflict || p.problem.is_some() {
            return Err("Wait for settings to sync before using AI.");
        }
        headers.set("X-Mail-Preferences", &p.rev).map_err(|_| OFFLINE)
    })
}

pub fn prefs() -> Option<String> {
    PREFS.with_borrow(|d| d.value.as_deref().map(str::to_owned))
}
pub fn pending() -> bool {
    [&MAILBOX, &PREFS].iter().any(|key| key.with_borrow(|d| d.pushing || d.missed))
}
pub fn status() -> &'static str {
    if [&MAILBOX, &PREFS].iter().any(|key| key.with_borrow(|d| d.pushing)) {
        return "Saving…";
    }
    MAILBOX.with_borrow(|d| d.problem).or_else(|| PREFS.with_borrow(|d| d.problem)).unwrap_or("Synced")
}

async fn old_cache() -> Result<Option<Cache>> {
    let storage = web_sys::window().ok_or(LOCAL)?.caches().map_err(|_| LOCAL)?;
    let name = "personal-mail-v1";
    if JsFuture::from(storage.has(name)).await.map_err(|_| LOCAL)?.as_bool() != Some(true) {
        return Ok(None);
    }
    JsFuture::from(storage.open(name)).await.map_err(|_| LOCAL)?.dyn_into().map(Some).map_err(|_| LOCAL)
}
async fn read_text(r: &Response) -> Result<String> {
    JsFuture::from(r.text().map_err(|_| OFFLINE)?).await.map_err(|_| OFFLINE)?.as_string().ok_or(OFFLINE)
}
async fn cached(path: &str) -> Result<Option<(String, bool, Text)>> {
    let Some(cache) = old_cache().await? else { return Ok(None) };
    let hit = JsFuture::from(cache.match_with_str(path)).await.map_err(|_| LOCAL)?;
    if hit.is_undefined() {
        return Ok(None);
    }
    let resp: Response = hit.dyn_into().map_err(|_| LOCAL)?;
    let body = read_text(&resp).await?;
    let (rev, rest) = body.split_once('\n').ok_or(LOCAL)?;
    let (state, text) = rest.split_once('\n').ok_or(LOCAL)?;
    if !matches!(state, "saved" | "pending") || !text.starts_with('{') {
        return Err(LOCAL);
    }
    Ok(Some((rev.to_owned(), state == "pending", Rc::from(text))))
}
async fn retire(path: &str, body: &str) -> Result<()> {
    let key = if path == MAIL { crate::keep::MAILBOX_KEY } else { crate::web::UI_KEY };
    if let Some(store) = web_sys::window().and_then(|w| w.local_storage().ok().flatten())
        && let Some(prior) = store.get_item(key).map_err(|_| LOCAL)?
    {
        if prior != body && path == MAIL {
            return Err("Earlier mailbox copy differs");
        }
        store.remove_item(key).map_err(|_| LOCAL)?;
    }
    if let Some(c) = old_cache().await? {
        JsFuture::from(c.delete_with_str(path)).await.map_err(|_| LOCAL)?;
        if !JsFuture::from(c.match_with_str(path)).await.map_err(|_| LOCAL)?.is_undefined() {
            return Err(LOCAL);
        }
    }
    Ok(())
}

async fn exchange(path: &str, patch: Option<(&str, &str, &str)>) -> Result<(String, Option<Text>)> {
    let window = web_sys::window().ok_or(OFFLINE)?;
    let limit = if patch.is_some() { 60_000 } else { 10_000 };
    let guard = Watch::start(&window, Arc::default(), Some(limit)).map_err(|_| OFFLINE)?;
    let h = Headers::new().map_err(|_| OFFLINE)?;
    h.set("X-Personal-Mail", "1").map_err(|_| OFFLINE)?;
    let init = RequestInit::new();
    init.set_signal(Some(&guard.controller.signal()));
    init.set_cache(web_sys::RequestCache::NoStore);
    init.set_mode(web_sys::RequestMode::SameOrigin);
    init.set_redirect(web_sys::RequestRedirect::Error);
    if path == MAIL {
        h.set("X-Mail-Rescan", "1").map_err(|_| OFFLINE)?;
        h.set("X-Inbox-Page", &crate::web::page_number().to_string()).map_err(|_| OFFLINE)?;
    }
    if let Some((rev, base, next)) = patch {
        let (pre, post, bytes) = if path == MAIL { (0, 0, next.as_bytes()) } else { crate::changes::delta(base.as_bytes(), next.as_bytes()) };
        init.set_method("PATCH");
        for (key, value) in
            [("If-Match", rev), ("Content-Type", "application/octet-stream"), ("X-Prefix", &pre.to_string()), ("X-Suffix", &post.to_string())]
        {
            h.set(key, value).map_err(|_| OFFLINE)?;
        }
        init.set_body(&js_sys::Uint8Array::from(bytes));
    }
    init.set_headers(&h);
    let r: Response = JsFuture::from(window.fetch_with_str_and_init(path, &init)).await.map_err(|_| OFFLINE)?.dyn_into().map_err(|_| OFFLINE)?;
    if patch.is_some() && matches!(r.status(), 429 | 503) {
        return Err(BUSY);
    }
    if r.headers().get("X-Mail-Storage").ok().flatten().as_deref() != Some("aes-gcm-v1") {
        return Err("Encrypted server unavailable · reopen Personal Mail");
    }
    RECEIVE_ONLY.with(|flag| flag.set(r.headers().get("X-Mail-Receive-Only").ok().flatten().as_deref() == Some("1")));
    RELAY_LOGIN.set(r.headers().get("X-Mail-Gmail-Login").ok().flatten().as_deref() == Some("relay"));
    GMAIL_API.with(|flag| flag.set(r.headers().get("X-Mail-Gmail-API").ok().flatten().as_deref() == Some("1")));
    match r.status() {
        412 => return Err(CONFLICT),
        413 => return Err("Storage limit reached · export your mailbox"),
        401 | 403 => return Err("Session expired · reopen Personal Mail"),
        200 | 204 => (),
        _ => return Err(OFFLINE),
    }
    if path == MAIL {
        let count =
            r.headers().get("X-Inbox-Total").ok().flatten().and_then(|v| v.parse::<usize>().ok()).ok_or("Update the Go relay for Inbox pages")?;
        TOTAL.with(|n| n.set(count));
    }
    let rev = r.headers().get("ETag").ok().flatten().ok_or(OFFLINE)?;
    let text = if r.status() == 200 { Some(Rc::from(read_text(&r).await?)) } else { None };
    Ok((rev, text))
}

async fn load(path: &'static str, legacy: Option<String>, writable: bool) {
    let mut d = Doc { rev: EMPTY.to_owned(), ..Default::default() };
    match cached(path).await {
        Ok(Some((rev, dirty, value))) => {
            d.rev = rev;
            d.value = Some(value);
            d.dirty = dirty;
        }
        Ok(None) => {
            d.value = legacy.map(Rc::from);
            d.dirty = d.value.is_some();
        }
        Err(e) => {
            d.problem = Some(if path == MAIL { e } else { "Previous preference cache unreadable" });
            d.cache_blocked = true;
            d.value = legacy.map(Rc::from);
            d.dirty = d.value.is_some();
        }
    }
    match exchange(path, None).await {
        Ok((rev, remote)) => {
            d.loaded = true;
            if d.value == remote {
                d.dirty = false;
            } else if d.dirty && rev != d.rev || remote.is_none() && d.rev != EMPTY && d.value.is_some() {
                d.problem = Some(CONFLICT);
                d.conflict = true;
            } else if !d.dirty {
                d.value = remote.clone();
            }
            if !d.conflict {
                d.rev = rev;
                d.base = remote;
                if writable
                    && !d.cache_blocked
                    && !d.dirty
                    && let Some(data) = &d.value
                {
                    d.problem = retire(path, data).await.err();
                }
            }
        }
        Err(e) => d.problem = Some(e),
    }
    let upload = writable && d.loaded && d.dirty && !d.conflict && !d.cache_blocked;
    slot(path).with_borrow_mut(|s| *s = d);
    if upload {
        start(path);
    }
}
pub async fn open(writable: bool, mail: Option<String>, ui: Option<String>) {
    futures_util::future::join(load(MAIL, mail, writable), load(UI, ui, writable)).await;
}

pub fn store(mail: bool, text: &str) -> Result<()> {
    let path = if mail { MAIL } else { UI };
    if text.len() > if mail { 64 << 20 } else { 2 << 20 } {
        return Err("Storage limit reached. Export your mailbox.");
    }
    if slot(path).with_borrow(|d| d.conflict) {
        return Err(CONFLICT);
    }
    if slot(path).with_borrow(|d| d.cache_blocked || !d.loaded) {
        return Err(OFFLINE);
    }
    let run = slot(path).with_borrow_mut(|d| {
        if d.value.as_deref() == Some(text) {
            return false;
        }
        d.value = Some(Rc::from(text));
        d.dirty = true;
        true
    });
    if run {
        start(path);
    }
    Ok(())
}

pub fn retry() {
    for path in [MAIL, UI] {
        if slot(path).with_borrow(|d| d.loaded && d.dirty && !d.conflict && !d.cache_blocked) {
            start(path)
        }
    }
}
fn start(path: &'static str) {
    let key = slot(path);
    if key.with_borrow_mut(|d| std::mem::replace(&mut d.pushing, true)) {
        return;
    }
    spawn_local(async move {
        loop {
            let (rev, base, value, conflict) = key.with_borrow(|d| (d.rev.clone(), d.base.clone(), d.value.clone(), d.conflict));
            let Some(text) = value else { break };
            // Retry explicit transient refusals only. Preserve If-Match and the exact snapshot
            // across every attempt. An uncertain response or a concurrent edit stops the loop.
            let patch = Some((rev.as_str(), base.as_deref().unwrap_or(""), text.as_ref()));
            let mut updated = if conflict { Err(CONFLICT) } else { exchange(path, patch).await };
            for delay in [500, 1500, 4500] {
                if !matches!(updated, Err(BUSY)) {
                    break;
                }
                let Some(window) = web_sys::window() else { break };
                let timer = js_sys::Promise::new(&mut |resolve, reject| {
                    if window.set_timeout_with_callback_and_timeout_and_arguments_0(&resolve, delay).is_err() {
                        let _ = reject.call0(&wasm_bindgen::JsValue::NULL);
                    }
                });
                if JsFuture::from(timer).await.is_err() || crate::screen_lock::covered() {
                    break;
                }
                updated = exchange(path, patch).await;
            }
            let mut new_rev = None;
            let mut missed = false;
            let problem = match updated {
                Ok((v, batch)) => {
                    if path == MAIL && batch.is_some() {
                        RESCAN.with_borrow_mut(|r| *r = batch);
                    }
                    let error = retire(path, &text).await.err();
                    new_rev = Some(v);
                    error
                }
                Err(e) => {
                    missed = true;
                    Some(e)
                }
            };
            let again = key.with_borrow_mut(|d| {
                d.problem = problem;
                d.conflict |= problem == Some(CONFLICT);
                d.missed = missed;
                let changed = d.value.as_deref() != Some(text.as_ref());
                if let Some(v) = new_rev {
                    d.rev = v;
                    d.base = Some(text);
                    d.dirty = changed;
                }
                changed
            });
            if !again {
                break;
            }
        }
        key.with_borrow_mut(|d| d.pushing = false);
    });
}
