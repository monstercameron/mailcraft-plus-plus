// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Lower the same inert blocks used by the desktop reader into bounded native
//! text runs. Never cross the Android bridge with source markup or style sheets.
use base64::{Engine, engine::general_purpose::STANDARD};
use mailcraft_html::{Block, BlockKind, Env, Marker, is_offered, parse_in, shows_html};
use mailcraft_model::{
    Message,
    shown::{PartIndex, is_picture},
};
use serde::Serialize;

const MAX_RUNS: usize = 2048;
const MAX_PICTURES: usize = 10;
const MAX_INLINE: usize = 1536 * 1024;

#[derive(Serialize)]
struct Run {
    text: String,
    style: u8,
    #[serde(skip_serializing_if = "Option::is_none")]
    target: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    picture: Option<String>,
}

#[derive(Default)]
struct Output {
    runs: Vec<Run>,
    chars: usize,
    pictures: usize,
    inline: usize,
    urls: usize,
}

fn https(url: &str) -> bool {
    url.len() <= 4096
        && url.get(..8).is_some_and(|s| s.eq_ignore_ascii_case("https://"))
        && !url.chars().any(|c| c.is_control() || c.is_whitespace() || c == '\\')
}

impl Output {
    fn push(&mut self, text: &str, style: u8, target: Option<&str>, picture: Option<String>) -> Option<()> {
        if self.runs.len() >= MAX_RUNS || text.len() > 262144 {
            return None;
        }
        self.chars += text.chars().count();
        if self.chars > 65536 {
            return None;
        }
        let target = target.filter(|s| https(s) && self.urls + s.len() <= 65536);
        self.urls += target.map_or(0, str::len);
        self.runs.push(Run { text: super::visible(text, 65536), style, target: target.map(str::to_owned), picture });
        Some(())
    }

    fn blocks(&mut self, blocks: &[Block], parts: &PartIndex<'_>, depth: usize, header: bool) -> Option<()> {
        if depth > 16 {
            return None;
        }
        for b in blocks {
            if let BlockKind::Table(t) = &b.kind {
                for row in &t.rows {
                    for cell in &row.cells {
                        self.blocks(&cell.blocks, parts, depth + 1, cell.header)?;
                    }
                }
                continue;
            }
            if let BlockKind::Image { src, width, height, data, .. } = &b.kind {
                if width.is_some_and(|v| v <= 2) || height.is_some_and(|v| v <= 2) {
                    continue;
                }
                let alt = super::visible(&b.text(), 160);
                let mut picture = None;
                if self.pictures < MAX_PICTURES {
                    if is_offered(src, *width, *height) && https(src) {
                        picture = Some(src.clone());
                    } else if let Some(bytes) = data.as_ref().map(|p| p.0.as_slice()).or_else(|| parts.find(src).map(|(_, a)| a.data.as_slice()))
                        && is_picture(bytes)
                        && bytes.len() <= MAX_INLINE - self.inline
                    {
                        self.inline += bytes.len();
                        picture = Some(format!("inline:{}", STANDARD.encode(bytes)));
                    }
                }
                if picture.is_some() {
                    self.pictures += 1;
                }
                if picture.is_some() || !alt.is_empty() {
                    self.push(&alt, 0, None, picture)?;
                }
                continue;
            }
            if !self.runs.is_empty() {
                self.push(if b.space > 0 { "\n\n" } else { "\n" }, 0, None, None)?;
            }
            if b.quote > 0 {
                self.push("│ ", 2, None, None)?;
            }
            let mut base = u8::from(header);
            match &b.kind {
                BlockKind::Heading(_) => base |= 33,
                BlockKind::Preformatted => base |= 16,
                BlockKind::Rule => self.push("────────", 0, None, None)?,
                BlockKind::ListItem { marker, depth } => {
                    let label = match marker {
                        Marker::Number(n) => format!("{n}. "),
                        Marker::Bullet => "• ".into(),
                        Marker::Label(s) => format!("{} ", super::visible(s, 24)),
                        Marker::None => String::new(),
                    };
                    self.push(&format!("{}{label}", "  ".repeat(usize::from((*depth).min(5)))), 0, None, None)?;
                }
                _ => {}
            }
            for span in &b.spans {
                let style = base
                    | u8::from(span.bold)
                    | (u8::from(span.italic) << 1)
                    | (u8::from(span.underline) << 2)
                    | (u8::from(span.strike) << 3)
                    | (u8::from(span.code) << 4);
                self.push(&span.text, style, span.link.as_deref(), None)?;
            }
        }
        Some(())
    }
}

pub(crate) fn native(message: &Message) -> Option<String> {
    let html = message.body.html.as_deref()?;
    if html.len() > 3 * 1024 * 1024 {
        return None;
    }
    let parts = PartIndex::new(&message.attachments);
    let blocks = parse_in(html, &Env::for_pane(380., false)).blocks;
    if !shows_html(&blocks, &message.body.text, true, |src| parts.find(src).is_some()) {
        return None;
    }
    let mut out = Output::default();
    out.blocks(&blocks, &parts, 0, false)?;
    if out.pictures == 0 && out.runs.iter().all(|r| r.text.trim().is_empty()) {
        return None;
    }
    serde_json::to_string(&out.runs).ok()
}
