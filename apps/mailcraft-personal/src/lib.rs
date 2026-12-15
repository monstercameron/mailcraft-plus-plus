// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Validate the relay projection and parse MIME before crossing into Compose.
mod display;

use base64::{Engine, engine::general_purpose::STANDARD};
use mailcraft_model::quick_codes::{Kind, scan};
use serde::Deserialize;

#[derive(Deserialize)]
struct Page {
    snapshot: String,
    next: usize,
    folders: Vec<String>,
    rows: Vec<Row>,
}
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Row {
    id: String,
    sender: String,
    email: String,
    subject: String,
    preview: String,
    summary: String,
    folder: String,
    date: i64,
    important: bool,
    read: bool,
    due: String,
    excluded: bool,
    categories: Vec<String>,
    raw: Option<String>,
    #[serde(rename = "body")]
    plain_display: Option<String>,
}
fn visible(s: &str, limit: usize) -> String {
    s.chars()
        .filter(|c| (!c.is_control() || matches!(c, '\n' | '\t')) && !matches!(c,'\u{202a}'..='\u{202e}'|'\u{2066}'..='\u{2069}'))
        .take(limit)
        .collect()
}
pub fn decode(bytes: &[u8]) -> Option<Vec<String>> {
    decode_page(bytes, true)
}

pub fn decode_page(bytes: &[u8], detail: bool) -> Option<Vec<String>> {
    if bytes.len() > 13 * 1024 * 1024 {
        return None;
    }
    let page: Page = serde_json::from_slice(bytes).ok()?;
    let valid = |s: &str| s.len() == 64 && s.bytes().all(|b| b.is_ascii_hexdigit());
    if !valid(&page.snapshot) || page.rows.len() > 30 || page.folders.len() > 512 || page.next > 100000 {
        return None;
    }
    let mut out = vec![page.snapshot, page.next.to_string(), page.folders.len().to_string()];
    out.extend(page.folders.into_iter().map(|f| visible(&f, 128)));
    let render = detail && page.rows.len() == 1;
    for r in page.rows {
        if !valid(&r.id) || r.date < 0 || r.date > 253402300799 || r.categories.len() > 256 {
            return None;
        }
        let mut rich = None;
        let body = if let Some(encoded) = r.raw {
            let data = STANDARD.decode(encoded).ok()?;
            if data.len() > 8 * 1024 * 1024 {
                return None;
            }
            let message = mailcraft_mime_model::parse(&data);
            let body = message.shown_text().into_owned();
            if render {
                rich = display::native(&message);
            }
            body
        } else {
            r.plain_display.unwrap_or_default()
        };
        let code = if r.excluded {
            String::new()
        } else {
            scan(&r.subject, if body.is_empty() { &r.preview } else { &body }, false)
                .into_iter()
                .find(|(k, _)| *k == Kind::Verification)
                .map(|(_, v)| v)
                .unwrap_or_default()
        };
        out.extend([
            r.id,
            visible(&r.sender, 256),
            visible(&r.email, 320),
            visible(&r.subject, 512),
            visible(&r.preview, 512),
            visible(&body, 65536),
            if r.excluded { String::new() } else { visible(&r.summary, 4000) },
            visible(&r.folder, 128),
            r.date.to_string(),
            r.important.to_string(),
            r.read.to_string(),
            if r.excluded { String::new() } else { visible(&r.due, 10) },
            code,
            r.excluded.to_string(),
            r.categories.iter().take(24).map(|s| visible(s, 64).replace('\n', " ")).collect::<Vec<_>>().join("\n"),
            rich.unwrap_or_default(),
        ]);
    }
    Some(out)
}

#[cfg(target_os = "android")]
mod bridge {
    use jni::{
        EnvUnowned, jni_mangle,
        objects::{JByteArray, JObject, JObjectArray},
    };
    #[jni_mangle("work.mailcraft.personal.Codec")]
    pub fn unpack<'a>(mut env: EnvUnowned<'a>, _obj: JObject<'a>, input: JByteArray<'a>, detail: i32) -> JObjectArray<'a> {
        env.with_env(|e| -> jni::errors::Result<_> {
            let fields = super::decode_page(&e.convert_byte_array(input)?, detail == 1).unwrap_or_default();
            let out = e.new_object_array(fields.len() as i32, jni::jni_str!("java/lang/String"), JObject::null())?;
            for (i, v) in fields.iter().enumerate() {
                let s = e.new_string(v)?;
                out.set_element(e, i, &s)?;
            }
            Ok(out)
        })
        .resolve::<jni::errors::ThrowRuntimeExAndDefault>()
    }
}
