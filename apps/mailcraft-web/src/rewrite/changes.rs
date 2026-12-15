// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Pure-Rust word diff for comparing an original passage with a suggested rewrite.

/// Maximum dynamic-programming cells before falling back to a coarse diff.
pub const MAX_DIFF_CELLS: usize = 262_144;
/// Maximum tokens per side before falling back without further tokenization.
pub const MAX_TOKENS: usize = 16_384;

/// How a piece of text relates to the original and rewritten passages.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Kind {
    Same,
    Removed,
    Added,
}

/// A contiguous run of text with one diff status.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Part {
    pub kind: Kind,
    pub text: String,
}

/// Inline word-diff result comparing `before` to `after`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Changes {
    pub parts: Vec<Part>,
    pub changed: bool,
    pub fallback: bool,
}

/// Compare `before` and `after` at word/token granularity, preserving exact
/// whitespace and Unicode codepoints. Falls back to a coarse diff when the
/// changed middle exceeds [`MAX_DIFF_CELLS`] or either side exceeds [`MAX_TOKENS`].
pub fn diff(before: &str, after: &str) -> Changes {
    if before == after {
        let parts = if before.is_empty() { Vec::new() } else { vec![Part { kind: Kind::Same, text: before.to_owned() }] };
        return Changes { parts, changed: false, fallback: false };
    }
    if before.is_empty() {
        return Changes { parts: vec![Part { kind: Kind::Added, text: after.to_owned() }], changed: true, fallback: false };
    }
    if after.is_empty() {
        return Changes { parts: vec![Part { kind: Kind::Removed, text: before.to_owned() }], changed: true, fallback: false };
    }

    let (Some(old_tokens), Some(new_tokens)) = (tokenize_capped(before, MAX_TOKENS), tokenize_capped(after, MAX_TOKENS)) else {
        return fallback_chars(before, after);
    };

    let prefix = old_tokens.iter().zip(&new_tokens).take_while(|(a, b)| a == b).count();
    let old_rem = old_tokens.len().saturating_sub(prefix);
    let new_rem = new_tokens.len().saturating_sub(prefix);
    let max_suffix = old_rem.min(new_rem);
    let suffix = old_tokens.iter().rev().zip(new_tokens.iter().rev()).take(max_suffix).take_while(|(a, b)| a == b).count();

    let old_end = old_tokens.len().saturating_sub(suffix);
    let new_end = new_tokens.len().saturating_sub(suffix);
    let head = old_tokens.get(..prefix).unwrap_or_default();
    let old_mid = old_tokens.get(prefix..old_end).unwrap_or_default();
    let new_mid = new_tokens.get(prefix..new_end).unwrap_or_default();
    let tail = old_tokens.get(old_end..).unwrap_or_default();

    let mut out = Builder::new();
    out.push_slice(Kind::Same, head);

    let fallback = if old_mid.is_empty() || new_mid.is_empty() {
        out.push_slice(Kind::Removed, old_mid);
        out.push_slice(Kind::Added, new_mid);
        false
    } else {
        let cols = new_mid.len().saturating_add(1);
        let cells = old_mid.len().checked_add(1).and_then(|rows| rows.checked_mul(cols));
        if let Some(total) = cells.filter(|&count| count <= MAX_DIFF_CELLS) {
            diff_lcs(&mut out, old_mid, new_mid, cols, total);
            false
        } else {
            out.push_slice(Kind::Removed, old_mid);
            out.push_slice(Kind::Added, new_mid);
            true
        }
    };

    out.push_slice(Kind::Same, tail);
    let parts = out.finish();
    let changed = parts.iter().any(|part| part.kind != Kind::Same);
    Changes { parts, changed, fallback }
}

struct Builder {
    parts: Vec<Part>,
    removed: String,
    added: String,
}

impl Builder {
    fn new() -> Self {
        Self { parts: Vec::new(), removed: String::new(), added: String::new() }
    }

    fn flush(&mut self) {
        if !self.removed.is_empty() {
            self.parts.push(Part { kind: Kind::Removed, text: std::mem::take(&mut self.removed) });
        }
        if !self.added.is_empty() {
            self.parts.push(Part { kind: Kind::Added, text: std::mem::take(&mut self.added) });
        }
    }

    fn push(&mut self, kind: Kind, text: &str) {
        if text.is_empty() {
            return;
        }
        match kind {
            Kind::Same => {
                self.flush();
                if let Some(last) = self.parts.last_mut().filter(|part| part.kind == Kind::Same) {
                    last.text.push_str(text);
                } else {
                    self.parts.push(Part { kind: Kind::Same, text: text.to_owned() });
                }
            }
            Kind::Removed => self.removed.push_str(text),
            Kind::Added => self.added.push_str(text),
        }
    }

    fn push_slice(&mut self, kind: Kind, tokens: &[&str]) {
        for tok in tokens {
            self.push(kind, tok);
        }
    }

    fn finish(mut self) -> Vec<Part> {
        self.flush();
        self.parts
    }
}

fn is_word_char(c: char) -> bool {
    c.is_alphanumeric() || c == '_'
}

fn is_combining_mark(c: char) -> bool {
    matches!(
        c,
        '\u{0300}'..='\u{036F}'
            | '\u{1AB0}'..='\u{1AFF}'
            | '\u{1DC0}'..='\u{1DFF}'
            | '\u{20D0}'..='\u{20FF}'
            | '\u{FE20}'..='\u{FE2F}'
    )
}

fn is_emoji_extend(c: char) -> bool {
    matches!(
        c,
        '\u{FE0E}'
            | '\u{FE0F}'
            | '\u{20E3}'
            | '\u{1F3FB}'..='\u{1F3FF}'
            | '\u{E0020}'..='\u{E007F}'
    )
}

fn tokenize_capped(text: &str, max_tokens: usize) -> Option<Vec<&str>> {
    let mut tokens = Vec::new();
    let mut chars = text.char_indices().peekable();
    while let Some((start, ch)) = chars.next() {
        if tokens.len() >= max_tokens {
            return None;
        }
        if ch == '\r' {
            if let Some(&(_, '\n')) = chars.peek() {
                chars.next();
            }
        } else if ch == '\n' {
            // Keep each line break as its own token.
        } else if ch.is_whitespace() {
            while let Some(&(_, next)) = chars.peek() {
                if next.is_whitespace() && next != '\n' && next != '\r' {
                    chars.next();
                } else {
                    break;
                }
            }
        } else if is_word_char(ch) {
            while let Some(&(idx, next)) = chars.peek() {
                let apostrophe = (next == '\'' || next == '\u{2019}')
                    && text.get(idx.saturating_add(next.len_utf8())..).and_then(|rest| rest.chars().next()).is_some_and(char::is_alphanumeric);
                if is_word_char(next) || is_combining_mark(next) || is_emoji_extend(next) || apostrophe {
                    chars.next();
                } else {
                    break;
                }
            }
        } else {
            if matches!(ch, '\u{1F1E6}'..='\u{1F1FF}')
                && let Some(&(_, next)) = chars.peek()
                && matches!(next, '\u{1F1E6}'..='\u{1F1FF}')
            {
                chars.next();
            }
            while let Some(&(_, next)) = chars.peek() {
                if is_combining_mark(next) || is_emoji_extend(next) {
                    chars.next();
                } else if next == '\u{200D}' {
                    chars.next();
                    if let Some(&(_, joined)) = chars.peek()
                        && !joined.is_whitespace()
                    {
                        chars.next();
                    }
                } else {
                    break;
                }
            }
        }
        let end = chars.peek().map_or(text.len(), |&(idx, _)| idx);
        if let Some(tok) = text.get(start..end) {
            tokens.push(tok);
        }
    }
    Some(tokens)
}

fn dp_get(dp: &[u32], cols: usize, row: usize, col: usize) -> u32 {
    row.checked_mul(cols).and_then(|base| base.checked_add(col)).and_then(|idx| dp.get(idx).copied()).unwrap_or(0)
}

fn dp_set(dp: &mut [u32], cols: usize, row: usize, col: usize, value: u32) {
    if let Some(slot) = row.checked_mul(cols).and_then(|base| base.checked_add(col)).and_then(|idx| dp.get_mut(idx)) {
        *slot = value;
    }
}

fn diff_lcs(out: &mut Builder, old_mid: &[&str], new_mid: &[&str], cols: usize, total: usize) {
    let mut dp = vec![0u32; total];
    for (i, &old_tok) in old_mid.iter().enumerate().rev() {
        for (j, &new_tok) in new_mid.iter().enumerate().rev() {
            let best = if old_tok == new_tok {
                dp_get(&dp, cols, i + 1, j + 1).saturating_add(1)
            } else {
                dp_get(&dp, cols, i + 1, j).max(dp_get(&dp, cols, i, j + 1))
            };
            dp_set(&mut dp, cols, i, j, best);
        }
    }

    let mut i = 0usize;
    let mut j = 0usize;
    while let (Some(&old_tok), Some(&new_tok)) = (old_mid.get(i), new_mid.get(j)) {
        if old_tok == new_tok {
            out.push(Kind::Same, old_tok);
            i += 1;
            j += 1;
        } else if dp_get(&dp, cols, i + 1, j) >= dp_get(&dp, cols, i, j + 1) {
            out.push(Kind::Removed, old_tok);
            i += 1;
        } else {
            out.push(Kind::Added, new_tok);
            j += 1;
        }
    }
    if let Some(rest) = old_mid.get(i..) {
        out.push_slice(Kind::Removed, rest);
    }
    if let Some(rest) = new_mid.get(j..) {
        out.push_slice(Kind::Added, rest);
    }
}

fn fallback_chars(before: &str, after: &str) -> Changes {
    let prefix: usize = before.chars().zip(after.chars()).take_while(|(a, b)| a == b).map(|(c, _)| c.len_utf8()).sum();
    let old_rest = before.get(prefix..).unwrap_or_default();
    let new_rest = after.get(prefix..).unwrap_or_default();
    let suffix: usize = old_rest.chars().rev().zip(new_rest.chars().rev()).take_while(|(a, b)| a == b).map(|(c, _)| c.len_utf8()).sum();
    let old_mid_end = old_rest.len().saturating_sub(suffix);
    let new_mid_end = new_rest.len().saturating_sub(suffix);

    let mut out = Builder::new();
    if let Some(head) = before.get(..prefix) {
        out.push(Kind::Same, head);
    }
    if let Some(mid) = old_rest.get(..old_mid_end) {
        out.push(Kind::Removed, mid);
    }
    if let Some(mid) = new_rest.get(..new_mid_end) {
        out.push(Kind::Added, mid);
    }
    if let Some(tail) = old_rest.get(old_mid_end..) {
        out.push(Kind::Same, tail);
    }
    let parts = out.finish();
    let changed = parts.iter().any(|part| part.kind != Kind::Same);
    Changes { parts, changed, fallback: true }
}
