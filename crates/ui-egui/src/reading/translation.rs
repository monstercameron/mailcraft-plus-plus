// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Local conservative language detection and opt-in reading-pane translation to English.
//!
//! Nothing is sent anywhere until the owner explicitly asks to translate a message. Only bounded
//! visible text is prepared for the host; original messages, replies, forwards, list previews and
//! drafts are never modified. All UI state is temporary and cleared when the window goes out of
//! sight ([`forget`]).

use std::collections::VecDeque;
use std::fmt::Write as _;
use std::sync::{Arc, Weak};

use egui::{Sense, Stroke, Ui, vec2};
use mailcraft_model::{Id, Message, shown::ShownBudget};
use sha2::{Digest as _, Sha256};

use super::{Place, remote};
use crate::theme::{Tokens, regular, semibold};
use crate::{MailApp, icons, widgets};

/// Most characters kept from a subject when preparing a translation request.
pub const MAX_SUBJECT_CHARS: usize = 240;
/// Most UTF-8 bytes kept from a subject when preparing a translation request.
pub const MAX_SUBJECT_BYTES: usize = 960;
/// Weighted character budget for a body excerpt so English output fits within the relay token cap.
pub const MAX_BODY_UNITS: usize = 6_000;
/// Most UTF-8 bytes kept from a body excerpt when preparing a translation request.
pub const MAX_BODY_BYTES: usize = 24 * 1024;
/// Most characters displayed for a translated subject.
pub const MAX_TRANSLATED_SUBJECT_CHARS: usize = 400;
/// Most characters displayed for a translated body.
pub const MAX_TRANSLATED_BODY_CHARS: usize = 16_000;

/// Most bytes of visible body text inspected by the local language detector.
const DETECT_BODY_BYTES: usize = 8 * 1024;
/// Most bytes of subject text inspected by the local language detector.
const DETECT_SUBJECT_BYTES: usize = 512;
/// Most tokens inspected by the local language detector.
const DETECT_MAX_WORDS: usize = 512;
/// Most translation statuses and view toggles kept in egui's temporary context data.
const MAX_TEMP_ENTRIES: usize = 64;

/// Common languages recognized locally without external dependencies.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum Language {
    English,
    Spanish,
    French,
    German,
    Italian,
    Portuguese,
    Dutch,
    Polish,
    Turkish,
    Swedish,
    Norwegian,
    Danish,
    Romanian,
    Czech,
    Indonesian,
    Vietnamese,
    Russian,
    Ukrainian,
    Greek,
    Arabic,
    Hebrew,
    Chinese,
    Japanese,
    Korean,
    Hindi,
    Thai,
}

impl Language {
    /// English display name (translated via `tl!` where shown).
    pub const fn label(self) -> &'static str {
        match self {
            Language::English => tl_later!("English"),
            Language::Spanish => tl_later!("Spanish"),
            Language::French => tl_later!("French"),
            Language::German => tl_later!("German"),
            Language::Italian => tl_later!("Italian"),
            Language::Portuguese => tl_later!("Portuguese"),
            Language::Dutch => tl_later!("Dutch"),
            Language::Polish => tl_later!("Polish"),
            Language::Turkish => tl_later!("Turkish"),
            Language::Swedish => tl_later!("Swedish"),
            Language::Norwegian => tl_later!("Norwegian"),
            Language::Danish => tl_later!("Danish"),
            Language::Romanian => tl_later!("Romanian"),
            Language::Czech => tl_later!("Czech"),
            Language::Indonesian => tl_later!("Indonesian"),
            Language::Vietnamese => tl_later!("Vietnamese"),
            Language::Russian => tl_later!("Russian"),
            Language::Ukrainian => tl_later!("Ukrainian"),
            Language::Greek => tl_later!("Greek"),
            Language::Arabic => tl_later!("Arabic"),
            Language::Hebrew => tl_later!("Hebrew"),
            Language::Chinese => tl_later!("Chinese"),
            Language::Japanese => tl_later!("Japanese"),
            Language::Korean => tl_later!("Korean"),
            Language::Hindi => tl_later!("Hindi"),
            Language::Thai => tl_later!("Thai"),
        }
    }
}

/// Conservative outcome of local language detection on a message's visible text.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Detection {
    /// Confidently English.
    English,
    /// Confidently a non-English language.
    Foreign(Language),
    /// Too short, mixed, technical, or uncertain; offer a fallback translate option without guessing.
    Unknown,
}

impl Detection {
    /// The detected foreign language, if one was identified with confidence.
    pub const fn foreign_language(self) -> Option<Language> {
        match self {
            Detection::Foreign(lang) => Some(lang),
            Detection::English | Detection::Unknown => None,
        }
    }
}

/// Identifies a specific message copy for temporary UI status and host translation lookup.
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct TargetKey {
    pub opening: u64,
    pub account: Id,
    pub message: Id,
    /// SHA-256 hex digest of the bounded visible subject and body excerpt.
    pub digest: String,
}

/// Bounded visible text prepared from a message for detection or opt-in translation.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SourceExcerpt {
    pub subject: String,
    pub body: String,
    pub digest: String,
    pub truncated: bool,
    pub has_code: bool,
    pub has_text: bool,
}

/// Sanitized English translation returned by the host.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct TranslatedMessage {
    pub subject: Option<String>,
    pub body: String,
    pub source_language: Option<String>,
    pub truncated: bool,
}

/// Host-published state for one message target.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum TranslationStatus {
    Translating,
    Ready(TranslatedMessage),
    Failed(String),
}

/// Explicit user request to translate one message's bounded visible text to English.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct TranslationRequest {
    pub key: TargetKey,
    pub subject: String,
    pub body: String,
    pub detected: Detection,
    pub truncated: bool,
}

/// Compute a domain-separated SHA-256 hex digest for a bounded subject and body pair.
pub fn content_digest(subject: &str, body: &str) -> String {
    let mut hasher = Sha256::new();
    hasher.update(b"mail-translation-v1\0");
    hasher.update(subject.as_bytes());
    hasher.update(b"\0");
    hasher.update(body.as_bytes());
    let mut hex = String::with_capacity(64);
    for byte in hasher.finalize() {
        let _ = write!(&mut hex, "{byte:02x}");
    }
    hex
}

/// Whether `m` is eligible for reading-pane translation UI under the same exclusions and
/// protections as the rest of MailCraft's reading helpers.
pub fn eligible(app: &MailApp, m: &Message, place: Place, stored: bool) -> bool {
    matches!(place, Place::Pane | Place::Window(_))
        && stored
        && m.id != 0
        && !m.draft
        && !m.unfetched
        && !m.only_a_part_here()
        && !m.parts_sealed
        && !m.has_original()
        && !m.body_is_kept()
        && !m.kept.as_ref().is_some_and(|k| k.failed)
        && !app.ui.scan_excluded(m)
        && !m.looks_protected()
}

/// Extract a bounded, sanitized visible-text excerpt from `m` without reading raw HTML or hidden text.
pub fn extract_source(m: &Message) -> Option<SourceExcerpt> {
    let shown = m.shown_within(&mut ShownBudget::of(512 * 1024))?;
    let (subject, subj_cut) = clip_subject(&m.subject);
    let (body, body_cut) = clip_body(&shown.text);
    let truncated = subj_cut || body_cut || shown.withheld.is_some();
    let has_text = count_letters(&subject).saturating_add(count_letters(&body)) >= 2;
    let has_code = super::contains_message_code(&subject, &body);
    let digest = content_digest(&subject, &body);
    Some(SourceExcerpt { subject, body, digest, truncated, has_code, has_text })
}

fn sanitize_line_breaks(text: &str) -> String {
    let mut out = String::with_capacity(text.len().min(MAX_BODY_BYTES));
    let mut prev_cr = false;
    for ch in text.chars() {
        if matches!(ch, '\0' | '\u{fffc}') {
            prev_cr = false;
            continue;
        }
        if ch == '\r' {
            out.push('\n');
            prev_cr = true;
            continue;
        }
        if ch == '\n' && prev_cr {
            prev_cr = false;
            continue;
        }
        prev_cr = false;
        out.push(ch);
    }
    out
}

fn clip_subject(raw: &str) -> (String, bool) {
    let cleaned = sanitize_line_breaks(raw);
    let trimmed = cleaned.trim();
    let mut out = String::new();
    let mut chars = 0usize;
    let mut cut = false;
    for ch in trimmed.chars() {
        let ch = if ch == '\n' { ' ' } else { ch };
        let next_bytes = out.len().saturating_add(ch.len_utf8());
        if chars >= MAX_SUBJECT_CHARS || next_bytes > MAX_SUBJECT_BYTES {
            cut = true;
            break;
        }
        out.push(ch);
        chars = chars.saturating_add(1);
    }
    (out.trim().to_owned(), cut)
}

fn char_unit_weight(ch: char) -> usize {
    if is_cjk_ideograph(ch) || is_kana(ch) || is_hangul(ch) { 3 } else { 1 }
}

fn clip_body(raw: &str) -> (String, bool) {
    let cleaned = sanitize_line_breaks(raw);
    let trimmed = cleaned.trim();
    let mut out = String::new();
    let mut units = 0usize;
    let mut cut = false;
    for ch in trimmed.chars() {
        let w = char_unit_weight(ch);
        let next_units = units.saturating_add(w);
        let next_bytes = out.len().saturating_add(ch.len_utf8());
        if next_units > MAX_BODY_UNITS || next_bytes > MAX_BODY_BYTES {
            cut = true;
            break;
        }
        out.push(ch);
        units = next_units;
    }
    if cut {
        // Avoid cutting cleanly mid-word when whitespace is close to the boundary.
        let floor = out.len().saturating_sub(64);
        if let Some((pos, _)) = out.char_indices().rev().take_while(|(i, _)| *i >= floor).find(|(_, c)| c.is_whitespace()) {
            out.truncate(pos);
        }
    }
    (out.trim().to_owned(), cut)
}

fn count_letters(s: &str) -> usize {
    s.chars().filter(|c| c.is_alphabetic()).take(64).count()
}

// ---------------------------------------------------------------------------
// Local conservative language detection (no external dependencies)
// ---------------------------------------------------------------------------

/// Detect whether visible email text is English, a confidently recognized foreign language,
/// or unknown/ambiguous.
pub fn detect_language(subject: &str, body: &str) -> Detection {
    let subject = strip_reply_prefixes(floor_slice(subject, DETECT_SUBJECT_BYTES));
    let body = floor_slice(body, DETECT_BODY_BYTES);
    let fresh_body = extract_unquoted_body(body);
    let body_sample = if count_letters(&fresh_body) >= 16 { fresh_body.as_str() } else { body };

    let mut scripts = ScriptCounts::default();
    let mut words: Vec<String> = Vec::new();
    let mut markers = MarkerCounts::default();

    for source in [subject, body_sample] {
        for raw in source.split_whitespace() {
            if words.len() >= DETECT_MAX_WORDS && scripts.total >= 256 {
                break;
            }
            if looks_like_noise_token(raw) {
                continue;
            }
            if raw.contains('¿') || raw.contains('¡') {
                markers.spanish_punct = markers.spanish_punct.saturating_add(1);
            }
            for ch in raw.chars() {
                if ch.is_alphabetic() {
                    scripts.record(ch);
                    markers.record(ch);
                }
            }
            if words.len() < DETECT_MAX_WORDS {
                push_clean_words(raw, &mut words);
            }
        }
    }

    if scripts.total < 4 {
        return Detection::Unknown;
    }

    let non_latin = scripts.total.saturating_sub(scripts.latin);
    if non_latin >= 4 && non_latin.saturating_mul(100) / scripts.total >= 30 {
        return detect_non_latin(&scripts, &markers, &words, non_latin);
    }

    if scripts.latin < 12 || words.len() < 3 {
        return Detection::Unknown;
    }

    detect_latin(&words, &markers)
}

fn floor_slice(s: &str, max_bytes: usize) -> &str {
    if s.len() <= max_bytes {
        return s;
    }
    let end = s.floor_char_boundary(max_bytes);
    s.get(..end).unwrap_or("")
}

fn strip_reply_prefixes(mut subject: &str) -> &str {
    for _ in 0..4 {
        let trimmed = subject.trim_start();
        let rest = trimmed
            .get(..3)
            .filter(|p| {
                p.eq_ignore_ascii_case("re:") || p.eq_ignore_ascii_case("fw:") || p.eq_ignore_ascii_case("aw:") || p.eq_ignore_ascii_case("sv:")
            })
            .and_then(|_| trimmed.get(3..))
            .or_else(|| trimmed.get(..4).filter(|p| p.eq_ignore_ascii_case("fwd:")).and_then(|_| trimmed.get(4..)))
            .or_else(|| trimmed.get(..5).filter(|p| p.eq_ignore_ascii_case("antw:")).and_then(|_| trimmed.get(5..)));
        match rest {
            Some(next) => subject = next,
            None => return trimmed,
        }
    }
    subject.trim_start()
}

fn extract_unquoted_body(body: &str) -> String {
    let mut out = String::new();
    for raw in body.lines().take(128) {
        let line = raw.trim();
        if line.is_empty() {
            continue;
        }
        let lower = line.to_ascii_lowercase();
        if line == "--"
            || line.starts_with('>')
            || lower.starts_with("from:")
            || lower.starts_with("sent:")
            || lower.starts_with("date:")
            || lower.starts_with("subject:")
            || (lower.starts_with("on ") && lower.ends_with("wrote:"))
            || lower.trim_start_matches(['-', ' ']).starts_with("original message")
            || lower.trim_start_matches(['-', ' ']).starts_with("forwarded message")
        {
            break;
        }
        if !out.is_empty() {
            out.push(' ');
        }
        out.push_str(line);
        if out.len() >= DETECT_BODY_BYTES {
            break;
        }
    }
    out
}

fn looks_like_noise_token(token: &str) -> bool {
    let lower = token.to_ascii_lowercase();
    if lower.starts_with("http://")
        || lower.starts_with("https://")
        || lower.starts_with("www.")
        || lower.starts_with("mailto:")
        || lower.contains("://")
    {
        return true;
    }
    if token.contains('@') && token.contains('.') {
        return true;
    }
    // Skip identifiers, paths, hex strings, or code-like tokens containing digits or underscores.
    token.chars().any(|c| c.is_ascii_digit() || matches!(c, '_' | '/' | '\\' | '=' | '<' | '>' | '{' | '}' | '#'))
}

fn push_clean_words(raw: &str, out: &mut Vec<String>) {
    let trimmed = raw.trim_matches(|c: char| !c.is_alphabetic());
    if trimmed.is_empty() {
        return;
    }
    let lowered: String = trimmed.chars().flat_map(char::to_lowercase).collect();
    if lowered.chars().count() > 40 {
        return;
    }
    // Split French/Italian elisions such as `l'équipe` or `d'accord` while keeping English
    // contractions (`don't`, `it's`, `we're`) and French `c'est`/`j'ai` intact too.
    if let Some((left, right)) = lowered.split_once(['\'', '\u{2019}'])
        && !left.is_empty()
        && !right.is_empty()
    {
        if matches!(left, "l" | "d" | "qu" | "n" | "s" | "j" | "c" | "dell" | "nell" | "all" | "sull") {
            let mut prefix = String::with_capacity(left.len().saturating_add(1));
            prefix.push_str(left);
            prefix.push('\'');
            out.push(prefix);
            if right.chars().all(|c| c.is_alphabetic()) && out.len() < DETECT_MAX_WORDS {
                out.push(right.to_owned());
            }
            return;
        }
        let normalized = lowered.replace('\u{2019}', "'");
        out.push(normalized);
        return;
    }
    if lowered.chars().all(|c| c.is_alphabetic() || c == '-') {
        out.push(lowered);
    }
}

fn is_kana(ch: char) -> bool {
    matches!(ch, '\u{3040}'..='\u{30FF}' | '\u{31F0}'..='\u{31FF}')
}

fn is_cjk_ideograph(ch: char) -> bool {
    matches!(ch, '\u{3400}'..='\u{4DBF}' | '\u{4E00}'..='\u{9FFF}')
}

fn is_hangul(ch: char) -> bool {
    matches!(ch, '\u{1100}'..='\u{11FF}' | '\u{3130}'..='\u{318F}' | '\u{AC00}'..='\u{D7AF}')
}

fn is_latin(ch: char) -> bool {
    ch.is_ascii_alphabetic()
        || (matches!(ch, '\u{00C0}'..='\u{00FF}') && !matches!(ch, '\u{00D7}' | '\u{00F7}'))
        || matches!(ch, '\u{0100}'..='\u{024F}' | '\u{1E00}'..='\u{1EFF}')
}

#[derive(Default)]
struct ScriptCounts {
    total: usize,
    latin: usize,
    kana: usize,
    cjk: usize,
    hangul: usize,
    cyrillic: usize,
    greek: usize,
    arabic: usize,
    hebrew: usize,
    devanagari: usize,
    thai: usize,
}

impl ScriptCounts {
    fn record(&mut self, ch: char) {
        self.total = self.total.saturating_add(1);
        if is_latin(ch) {
            self.latin = self.latin.saturating_add(1);
        } else if is_kana(ch) {
            self.kana = self.kana.saturating_add(1);
        } else if is_cjk_ideograph(ch) {
            self.cjk = self.cjk.saturating_add(1);
        } else if is_hangul(ch) {
            self.hangul = self.hangul.saturating_add(1);
        } else if matches!(ch, '\u{0400}'..='\u{04FF}') {
            self.cyrillic = self.cyrillic.saturating_add(1);
        } else if matches!(ch, '\u{0370}'..='\u{03FF}') {
            self.greek = self.greek.saturating_add(1);
        } else if matches!(ch, '\u{0600}'..='\u{06FF}' | '\u{0750}'..='\u{077F}' | '\u{08A0}'..='\u{08FF}') {
            self.arabic = self.arabic.saturating_add(1);
        } else if matches!(ch, '\u{0590}'..='\u{05FF}') {
            self.hebrew = self.hebrew.saturating_add(1);
        } else if matches!(ch, '\u{0900}'..='\u{097F}') {
            self.devanagari = self.devanagari.saturating_add(1);
        } else if matches!(ch, '\u{0E00}'..='\u{0E7F}') {
            self.thai = self.thai.saturating_add(1);
        }
    }
}

#[derive(Default)]
struct MarkerCounts {
    spanish_punct: usize,
    spanish_tilde_n: usize,
    german_eszett: usize,
    german_umlaut: usize,
    french_special: usize,
    portuguese_tilde: usize,
    polish_special: usize,
    turkish_special: usize,
    scandinavian_oe_ae: usize,
    swedish_aa_ae_oe: usize,
    romanian_special: usize,
    czech_special: usize,
    vietnamese_tone: usize,
    ukrainian_letters: usize,
    russian_letters: usize,
    persian_urdu_letters: usize,
}

impl MarkerCounts {
    fn record(&mut self, ch: char) {
        match ch {
            'ñ' | 'Ñ' => self.spanish_tilde_n = self.spanish_tilde_n.saturating_add(1),
            'ß' | 'ẞ' => self.german_eszett = self.german_eszett.saturating_add(1),
            'ä' | 'Ä' | 'ö' | 'Ö' | 'ü' | 'Ü' => {
                self.german_umlaut = self.german_umlaut.saturating_add(1);
                if matches!(ch, 'ä' | 'Ä' | 'ö' | 'Ö') {
                    self.swedish_aa_ae_oe = self.swedish_aa_ae_oe.saturating_add(1);
                }
            }
            'å' | 'Å' => {
                self.swedish_aa_ae_oe = self.swedish_aa_ae_oe.saturating_add(1);
                self.scandinavian_oe_ae = self.scandinavian_oe_ae.saturating_add(1);
            }
            'æ' | 'Æ' | 'ø' | 'Ø' => self.scandinavian_oe_ae = self.scandinavian_oe_ae.saturating_add(1),
            'œ' | 'Œ' | 'ç' | 'Ç' | 'è' | 'È' | 'ê' | 'Ê' | 'à' | 'À' | 'ù' | 'Ù' => {
                self.french_special = self.french_special.saturating_add(1);
            }
            'ã' | 'Ã' | 'õ' | 'Õ' => self.portuguese_tilde = self.portuguese_tilde.saturating_add(1),
            'ł' | 'Ł' | 'ą' | 'Ą' | 'ę' | 'Ę' | 'ś' | 'Ś' | 'ć' | 'Ć' | 'ź' | 'Ź' | 'ż' | 'Ż' | 'ń' | 'Ń' => {
                self.polish_special = self.polish_special.saturating_add(1);
            }
            'ğ' | 'Ğ' | 'ş' | 'Ş' | 'ı' | 'İ' => self.turkish_special = self.turkish_special.saturating_add(1),
            'ă' | 'Ă' | 'ș' | 'Ș' | 'ț' | 'Ț' | 'ţ' | 'Ţ' => self.romanian_special = self.romanian_special.saturating_add(1),
            'ě' | 'Ě' | 'ř' | 'Ř' | 'ů' | 'Ů' | 'č' | 'Č' | 'š' | 'Š' | 'ž' | 'Ž' => {
                self.czech_special = self.czech_special.saturating_add(1);
            }
            'đ' | 'Đ' | 'ơ' | 'Ơ' | 'ư' | 'Ư' | '\u{1EA0}'..='\u{1EF9}' => {
                self.vietnamese_tone = self.vietnamese_tone.saturating_add(1);
            }
            'і' | 'І' | 'ї' | 'Ї' | 'є' | 'Є' | 'ґ' | 'Ґ' => {
                self.ukrainian_letters = self.ukrainian_letters.saturating_add(1);
            }
            'ы' | 'Ы' | 'ъ' | 'Ъ' | 'э' | 'Э' | 'ё' | 'Ё' => {
                self.russian_letters = self.russian_letters.saturating_add(1);
            }
            'پ' | 'چ' | 'ژ' | 'گ' | 'ک' | 'ی' | 'ٹ' | 'ڈ' | 'ڑ' | 'ں' | 'ے' => {
                self.persian_urdu_letters = self.persian_urdu_letters.saturating_add(1);
            }
            _ => {}
        }
    }
}

fn detect_non_latin(scripts: &ScriptCounts, markers: &MarkerCounts, words: &[String], non_latin: usize) -> Detection {
    if scripts.kana >= 2 || (scripts.kana >= 1 && scripts.kana.saturating_add(scripts.cjk) >= 4) {
        return Detection::Foreign(Language::Japanese);
    }
    if scripts.hangul >= 3 && scripts.hangul >= scripts.cjk {
        return Detection::Foreign(Language::Korean);
    }
    if scripts.cjk >= 4 && scripts.kana == 0 && scripts.hangul == 0 && scripts.cjk.saturating_mul(100) / non_latin >= 60 {
        return Detection::Foreign(Language::Chinese);
    }
    if scripts.cyrillic >= 4 && scripts.cyrillic.saturating_mul(100) / non_latin >= 60 {
        return detect_cyrillic(markers, words);
    }
    if scripts.greek >= 4 && scripts.greek.saturating_mul(100) / non_latin >= 60 {
        return Detection::Foreign(Language::Greek);
    }
    if scripts.arabic >= 4 && scripts.arabic.saturating_mul(100) / non_latin >= 60 {
        if markers.persian_urdu_letters >= 2 {
            return Detection::Unknown;
        }
        return Detection::Foreign(Language::Arabic);
    }
    if scripts.hebrew >= 4 && scripts.hebrew.saturating_mul(100) / non_latin >= 60 {
        return Detection::Foreign(Language::Hebrew);
    }
    if scripts.devanagari >= 4 && scripts.devanagari.saturating_mul(100) / non_latin >= 60 {
        return Detection::Foreign(Language::Hindi);
    }
    if scripts.thai >= 4 && scripts.thai.saturating_mul(100) / non_latin >= 60 {
        return Detection::Foreign(Language::Thai);
    }
    Detection::Unknown
}

fn detect_cyrillic(markers: &MarkerCounts, words: &[String]) -> Detection {
    const UKRAINIAN: &[&str] =
        &["та", "що", "це", "для", "від", "про", "але", "як", "привіт", "дякую", "будь", "ласка", "завтра", "сьогодні", "вітаю"];
    const RUSSIAN: &[&str] = &[
        "что",
        "это",
        "для",
        "как",
        "привет",
        "спасибо",
        "пожалуйста",
        "здравствуйте",
        "завтра",
        "сегодня",
        "письмо",
        "встреча",
        "или",
        "если",
        "вас",
    ];
    let uk_words = words.iter().filter(|w| UKRAINIAN.contains(&w.as_str())).count();
    let ru_words = words.iter().filter(|w| RUSSIAN.contains(&w.as_str())).count();
    let uk_score = markers.ukrainian_letters.saturating_mul(3).saturating_add(uk_words.saturating_mul(3));
    let ru_score = markers.russian_letters.saturating_mul(3).saturating_add(ru_words.saturating_mul(3));
    if uk_score >= 3 && uk_score > ru_score.saturating_add(1) {
        Detection::Foreign(Language::Ukrainian)
    } else if ru_score >= 3 && ru_score > uk_score.saturating_add(1) {
        Detection::Foreign(Language::Russian)
    } else {
        Detection::Unknown
    }
}

struct LatinProfile {
    lang: Language,
    strong: &'static [&'static str],
    moderate: &'static [&'static str],
}

const LATIN_PROFILES: &[LatinProfile] = &[
    LatinProfile {
        lang: Language::English,
        strong: &[
            "the", "and", "that", "with", "this", "from", "your", "have", "were", "been", "will", "would", "could", "should", "there", "their",
            "about", "please", "thank", "thanks", "regards", "meeting", "attached", "message", "tomorrow", "today", "because", "which", "when",
            "where", "what", "don't", "doesn't", "can't", "won't", "it's", "we're", "you're", "i'm", "i've", "hello", "update", "schedule",
        ],
        moderate: &["for", "are", "was", "not", "you", "our", "they", "them", "into", "also", "just", "can", "from", "hi", "email"],
    },
    LatinProfile {
        lang: Language::Spanish,
        strong: &[
            "los", "las", "del", "para", "como", "pero", "más", "muy", "también", "tambien", "hola", "gracias", "saludos", "buenos", "buenas",
            "días", "tardes", "estimado", "estimada", "adjunto", "correo", "mensaje", "reunión", "reunion", "mañana", "manana", "hoy", "puedes",
            "podemos", "está", "están", "estoy", "nosotros", "ustedes", "usted", "donde", "cuando", "porque", "quien", "sobre", "todos", "desde",
            "hasta", "siempre", "muchas", "mucho", "favor",
        ],
        moderate: &["el", "que", "por", "con", "una", "unos", "unas", "puede", "todo", "sin", "esta"],
    },
    LatinProfile {
        lang: Language::French,
        strong: &[
            "les",
            "des",
            "dans",
            "pour",
            "avec",
            "sur",
            "pas",
            "vous",
            "nous",
            "votre",
            "notre",
            "cette",
            "sont",
            "être",
            "etre",
            "avoir",
            "mais",
            "aussi",
            "tout",
            "tous",
            "très",
            "tres",
            "bonjour",
            "bonsoir",
            "merci",
            "cordialement",
            "salutations",
            "madame",
            "monsieur",
            "veuillez",
            "pièce",
            "jointe",
            "demain",
            "aujourd'hui",
            "réunion",
            "chez",
            "depuis",
            "pendant",
            "entre",
            "donc",
            "encore",
            "pouvez",
            "pouvons",
            "suis",
            "êtes",
            "sommes",
            "c'",
            "j'",
            "qu'",
            "l'",
            "d'",
            "n'",
            "s'",
        ],
        moderate: &["une", "plus", "bien", "sans", "peut"],
    },
    LatinProfile {
        lang: Language::German,
        strong: &[
            "der",
            "das",
            "den",
            "dem",
            "ein",
            "eine",
            "einer",
            "einem",
            "einen",
            "und",
            "oder",
            "nicht",
            "mit",
            "für",
            "fuer",
            "von",
            "auf",
            "aus",
            "bei",
            "nach",
            "über",
            "ueber",
            "unter",
            "auch",
            "noch",
            "schon",
            "aber",
            "wenn",
            "weil",
            "dass",
            "wir",
            "ihr",
            "ihre",
            "ihren",
            "ihrem",
            "uns",
            "unser",
            "bitte",
            "danke",
            "vielen",
            "dank",
            "guten",
            "grüße",
            "gruesse",
            "freundlichen",
            "geehrte",
            "geehrter",
            "anhang",
            "termin",
            "morgen",
            "heute",
            "nachricht",
            "können",
            "koennen",
            "möchte",
            "moechte",
            "haben",
            "sind",
            "wird",
            "werden",
            "wurde",
            "kann",
            "sehr",
            "herr",
            "frau",
            "jetzt",
            "hier",
            "diese",
            "dieser",
            "dieses",
        ],
        moderate: &["die", "des", "sie", "hallo"],
    },
    LatinProfile {
        lang: Language::Italian,
        strong: &[
            "gli",
            "della",
            "delle",
            "dello",
            "degli",
            "nella",
            "nelle",
            "nello",
            "sulla",
            "che",
            "sono",
            "siamo",
            "siete",
            "questo",
            "questa",
            "questi",
            "queste",
            "anche",
            "molto",
            "tutto",
            "tutti",
            "ciao",
            "buongiorno",
            "buonasera",
            "grazie",
            "saluti",
            "cordiali",
            "gentile",
            "allegato",
            "messaggio",
            "riunione",
            "domani",
            "oggi",
            "perché",
            "perche",
            "quando",
            "dove",
            "senza",
            "dopo",
            "prima",
            "sempre",
            "ancora",
            "può",
            "possiamo",
            "potete",
            "abbiamo",
            "avete",
            "vostro",
            "nostro",
            "essere",
            "avere",
            "dell'",
            "nell'",
            "all'",
            "sull'",
        ],
        moderate: &["per", "con", "una", "come", "sul"],
    },
    LatinProfile {
        lang: Language::Portuguese,
        strong: &[
            "não",
            "nao",
            "você",
            "voce",
            "vocês",
            "voces",
            "dos",
            "das",
            "pelo",
            "pela",
            "pelos",
            "pelas",
            "mais",
            "muito",
            "também",
            "olá",
            "ola",
            "obrigado",
            "obrigada",
            "atenciosamente",
            "abraços",
            "abracos",
            "prezado",
            "prezada",
            "anexo",
            "mensagem",
            "reunião",
            "reuniao",
            "amanhã",
            "amanha",
            "hoje",
            "podemos",
            "estão",
            "estao",
            "estou",
            "estamos",
            "nosso",
            "nossa",
            "seus",
            "suas",
            "isso",
            "isto",
            "aqui",
            "onde",
            "quando",
            "porque",
            "sobre",
            "tudo",
            "todos",
            "até",
            "ainda",
            "agora",
            "bom",
            "boa",
            "tarde",
            "noite",
        ],
        moderate: &["para", "com", "uma", "umas", "uns", "nos", "nas", "como", "pode", "sem", "seu", "sua"],
    },
    LatinProfile {
        lang: Language::Dutch,
        strong: &[
            "het",
            "een",
            "van",
            "voor",
            "niet",
            "zijn",
            "maar",
            "ook",
            "nog",
            "wel",
            "naar",
            "bij",
            "uit",
            "door",
            "onder",
            "tussen",
            "deze",
            "dit",
            "wij",
            "jij",
            "jullie",
            "hun",
            "onze",
            "uw",
            "hebben",
            "heeft",
            "wordt",
            "worden",
            "kunnen",
            "zou",
            "zullen",
            "groeten",
            "vriendelijke",
            "bedankt",
            "beste",
            "geachte",
            "bijlage",
            "bericht",
            "vergadering",
            "vandaag",
            "alstublieft",
            "graag",
            "hierbij",
            "wanneer",
            "waar",
            "omdat",
            "echter",
            "indien",
            "verzoek",
            "goedemorgen",
            "goedemiddag",
        ],
        moderate: &["met", "over", "die", "dat", "ons", "kan", "dank", "morgen"],
    },
    LatinProfile {
        lang: Language::Polish,
        strong: &[
            "się",
            "jest",
            "są",
            "oraz",
            "ale",
            "jak",
            "czy",
            "dla",
            "przez",
            "przy",
            "bez",
            "pod",
            "nad",
            "przed",
            "tego",
            "tej",
            "tym",
            "bardzo",
            "dziękuję",
            "dziekuje",
            "dzień",
            "dzien",
            "dobry",
            "pozdrawiam",
            "cześć",
            "czesc",
            "witam",
            "proszę",
            "prosze",
            "wiadomość",
            "wiadomosc",
            "załączniku",
            "spotkanie",
            "jutro",
            "dzisiaj",
            "można",
            "mozna",
            "będzie",
            "bedzie",
            "mamy",
            "pani",
            "państwa",
        ],
        moderate: &["nie", "tak", "ten", "od", "po", "ze", "pan", "mam"],
    },
    LatinProfile {
        lang: Language::Turkish,
        strong: &[
            "bir",
            "için",
            "icin",
            "ile",
            "olan",
            "olarak",
            "daha",
            "çok",
            "cok",
            "gibi",
            "ama",
            "fakat",
            "veya",
            "değil",
            "degil",
            "yok",
            "merhaba",
            "teşekkür",
            "tesekkur",
            "teşekkürler",
            "tesekkurler",
            "saygılar",
            "saygilar",
            "iyi",
            "günler",
            "gunler",
            "lütfen",
            "lutfen",
            "mesaj",
            "toplantı",
            "toplanti",
            "yarın",
            "yarin",
            "bugün",
            "bugun",
            "ekli",
            "bilgi",
            "hakkında",
            "hakkinda",
            "kadar",
            "sonra",
            "önce",
            "once",
            "biz",
            "siz",
            "sizin",
            "bizim",
        ],
        moderate: &["ve", "bu", "var", "ben"],
    },
    LatinProfile {
        lang: Language::Swedish,
        strong: &[
            "och",
            "att",
            "för",
            "inte",
            "ska",
            "från",
            "på",
            "är",
            "ett",
            "detta",
            "dessa",
            "jag",
            "vår",
            "hej",
            "tack",
            "hälsningar",
            "vänliga",
            "bifogat",
            "möte",
            "imorgon",
            "meddelande",
            "gärna",
            "behöver",
            "skulle",
            "också",
            "mycket",
            "eller",
        ],
        moderate: &["det", "som", "med", "har", "kan", "men", "till", "var", "vid", "den", "du", "vi", "idag"],
    },
    LatinProfile {
        lang: Language::Norwegian,
        strong: &[
            "ikke", "skal", "fra", "på", "ett", "dette", "disse", "jeg", "dere", "vår", "deres", "hei", "takk", "hilsen", "vennlig", "vedlagt",
            "møte", "imorgen", "melding", "gjerne", "trenger", "skulle", "også", "mye",
        ],
        moderate: &["og", "det", "som", "for", "med", "har", "kan", "eller", "men", "til", "er", "var", "ved", "den", "du", "vi", "idag"],
    },
    LatinProfile {
        lang: Language::Danish,
        strong: &[
            "ikke",
            "skal",
            "fra",
            "på",
            "dette",
            "disse",
            "jeg",
            "jer",
            "vores",
            "jeres",
            "hej",
            "tak",
            "hilsen",
            "venlig",
            "vedhæftet",
            "møde",
            "imorgen",
            "besked",
            "gerne",
            "skulle",
            "også",
            "meget",
            "hvordan",
            "hvorfor",
        ],
        moderate: &["og", "det", "som", "for", "med", "har", "kan", "eller", "men", "til", "er", "var", "ved", "et", "den", "du", "vi", "idag"],
    },
    LatinProfile {
        lang: Language::Romanian,
        strong: &[
            "și",
            "este",
            "sunt",
            "pentru",
            "care",
            "din",
            "sau",
            "dar",
            "foarte",
            "bună",
            "buna",
            "ziua",
            "mulțumesc",
            "multumesc",
            "stimate",
            "atașat",
            "mesaj",
            "întâlnire",
            "mâine",
            "astăzi",
            "despre",
            "acest",
            "această",
            "noastră",
            "voastră",
            "vă",
            "rog",
            "în",
            "că",
        ],
        moderate: &["nu", "mai", "cu", "la", "pe", "salut"],
    },
    LatinProfile {
        lang: Language::Czech,
        strong: &[
            "že",
            "jsou",
            "jsem",
            "jsme",
            "není",
            "při",
            "přes",
            "nebo",
            "jako",
            "velmi",
            "dobrý",
            "dobry",
            "děkuji",
            "dekuji",
            "ahoj",
            "pozdravem",
            "prosím",
            "prosim",
            "zpráva",
            "schůzka",
            "zítra",
            "dnes",
            "příloze",
            "také",
            "tento",
            "tato",
            "který",
            "která",
            "bude",
            "může",
            "můžeme",
            "vám",
            "nám",
        ],
        moderate: &["pro", "ale", "den"],
    },
    LatinProfile {
        lang: Language::Indonesian,
        strong: &[
            "yang", "dan", "dari", "ini", "itu", "untuk", "dengan", "tidak", "pada", "adalah", "akan", "bisa", "dapat", "juga", "atau", "kami",
            "kita", "anda", "saya", "terima", "kasih", "selamat", "pagi", "siang", "sore", "mohon", "tolong", "lampiran", "pesan", "rapat", "besok",
            "hari", "sudah", "belum", "karena", "tentang", "salam", "hormat",
        ],
        moderate: &["di", "ke", "halo"],
    },
    LatinProfile {
        lang: Language::Vietnamese,
        strong: &[
            "của", "và", "là", "có", "không", "được", "cho", "với", "trong", "này", "xin", "chào", "cảm", "ơn", "vui", "lòng", "ngày", "mai", "hôm",
            "nay", "cuộc", "họp", "trân", "trọng", "anh", "chị", "gửi", "nhé", "về",
        ],
        moderate: &["đã", "sẽ", "tôi", "bạn", "chúng"],
    },
];

fn diacritic_bonus(lang: Language, markers: &MarkerCounts, word_hits: usize) -> usize {
    // Diacritics never decide on their own (protects English mail containing foreign names).
    if word_hits == 0 {
        return 0;
    }
    let raw = match lang {
        Language::Spanish => markers.spanish_punct.saturating_mul(3).saturating_add(markers.spanish_tilde_n.saturating_mul(2)),
        Language::German => markers.german_eszett.saturating_mul(4).saturating_add(markers.german_umlaut),
        Language::French => markers.french_special,
        Language::Portuguese => markers.portuguese_tilde.saturating_mul(3),
        Language::Polish => markers.polish_special.saturating_mul(2),
        Language::Turkish => markers.turkish_special.saturating_mul(2),
        Language::Swedish => markers.swedish_aa_ae_oe,
        Language::Norwegian | Language::Danish => markers.scandinavian_oe_ae.saturating_mul(2),
        Language::Romanian => markers.romanian_special.saturating_mul(2),
        Language::Czech => markers.czech_special.saturating_mul(2),
        Language::Vietnamese => markers.vietnamese_tone.saturating_mul(2),
        _ => 0,
    };
    raw.min(6)
}

fn detect_latin(words: &[String], markers: &MarkerCounts) -> Detection {
    let mut best_lang = None;
    let mut best_score = 0usize;
    let mut best_hits = 0usize;
    let mut second_score = 0usize;

    for profile in LATIN_PROFILES {
        let mut score = 0usize;
        let mut hits = 0usize;
        for word in words {
            if profile.strong.contains(&word.as_str()) {
                score = score.saturating_add(3);
                hits = hits.saturating_add(1);
            } else if profile.moderate.contains(&word.as_str()) {
                score = score.saturating_add(1);
                hits = hits.saturating_add(1);
            }
        }
        score = score.saturating_add(diacritic_bonus(profile.lang, markers, hits));
        if score > best_score {
            second_score = best_score;
            best_score = score;
            best_hits = hits;
            best_lang = Some(profile.lang);
        } else if score > second_score {
            second_score = score;
        }
    }

    let Some(lang) = best_lang else {
        return Detection::Unknown;
    };
    let word_count = words.len().max(1);
    let hit_percent = best_hits.saturating_mul(100) / word_count;
    let clear_margin = best_score >= second_score.saturating_mul(3) / 2 + 2;
    let enough_evidence = best_score >= 6 && best_hits >= 2 && hit_percent >= 12;

    if enough_evidence && clear_margin {
        if lang == Language::English { Detection::English } else { Detection::Foreign(lang) }
    } else {
        Detection::Unknown
    }
}

// ---------------------------------------------------------------------------
// Temporary egui context bridge between reading pane and host
// ---------------------------------------------------------------------------

#[derive(Clone, Default)]
struct StatusMap {
    entries: VecDeque<(TargetKey, TranslationStatus)>,
}

impl StatusMap {
    fn get(&self, key: &TargetKey) -> Option<&TranslationStatus> {
        self.entries.iter().find(|(k, _)| k == key).map(|(_, v)| v)
    }

    fn set(&mut self, key: TargetKey, status: TranslationStatus) {
        self.entries.retain(|(k, _)| k != &key);
        if self.entries.len() >= MAX_TEMP_ENTRIES {
            self.entries.pop_front();
        }
        self.entries.push_back((key, status));
    }

    fn remove(&mut self, key: &TargetKey) {
        self.entries.retain(|(k, _)| k != key);
    }

    fn retain(&mut self, keep: impl Fn(&TargetKey) -> bool) {
        self.entries.retain(|(k, _)| keep(k));
    }
}

#[derive(Clone, Default)]
struct ToggleMap {
    /// Stores explicit per-(Place, TargetKey) visibility preference (`true` = show translation).
    entries: VecDeque<((Place, TargetKey), bool)>,
}

impl ToggleMap {
    fn get(&self, place: Place, key: &TargetKey) -> Option<bool> {
        self.entries.iter().find(|((p, k), _)| *p == place && k == key).map(|(_, v)| *v)
    }

    fn set(&mut self, place: Place, key: TargetKey, show_translation: bool) {
        self.entries.retain(|((p, k), _)| !(*p == place && k == &key));
        if self.entries.len() >= MAX_TEMP_ENTRIES {
            self.entries.pop_front();
        }
        self.entries.push_back(((place, key), show_translation));
    }

    fn retain(&mut self, keep: impl Fn(&TargetKey) -> bool) {
        self.entries.retain(|((_, k), _)| keep(k));
    }
}

#[derive(Clone)]
struct CachedAnalysis {
    message: Weak<Message>,
    opening: u64,
    key: TargetKey,
    detection: Detection,
    excerpt: SourceExcerpt,
}

fn host_enabled_id() -> egui::Id {
    egui::Id::unique("reading-translation-host-enabled")
}

fn request_id() -> egui::Id {
    egui::Id::unique("reading-translation-request")
}

fn cancel_id() -> egui::Id {
    egui::Id::unique("reading-translation-cancel")
}

fn status_id() -> egui::Id {
    egui::Id::unique("reading-translation-status")
}

fn toggle_id() -> egui::Id {
    egui::Id::unique("reading-translation-toggle")
}

fn analysis_id() -> egui::Id {
    egui::Id::unique("reading-translation-analysis")
}

/// Enable or disable the translation UI bridge on `ctx` (enabled automatically on wasm32).
pub fn set_host_enabled(ctx: &egui::Context, enabled: bool) {
    ctx.data_mut(|d| {
        if enabled {
            d.insert_temp(host_enabled_id(), true);
        } else {
            d.remove::<bool>(host_enabled_id());
        }
    });
}

/// Whether the reading pane should show translation controls in this context.
pub fn host_enabled(ctx: &egui::Context) -> bool {
    cfg!(target_arch = "wasm32") || ctx.data(|d| d.get_temp::<bool>(host_enabled_id())).unwrap_or(false)
}

/// Take a pending user-initiated translation request, if one was clicked in this frame.
pub fn take_request(ctx: &egui::Context) -> Option<TranslationRequest> {
    ctx.data_mut(|d| {
        let value = d.get_temp::<TranslationRequest>(request_id());
        d.remove::<TranslationRequest>(request_id());
        value
    })
}

/// Take a pending user cancellation request, if Cancel was clicked while translating.
pub fn take_cancel(ctx: &egui::Context) -> Option<TargetKey> {
    ctx.data_mut(|d| {
        let value = d.get_temp::<TargetKey>(cancel_id());
        d.remove::<TargetKey>(cancel_id());
        value
    })
}

/// Publish host translation status for `key`.
pub fn set_status(ctx: &egui::Context, key: TargetKey, status: TranslationStatus) {
    let mut map = ctx.data(|d| d.get_temp::<StatusMap>(status_id())).unwrap_or_default();
    map.set(key, status);
    ctx.data_mut(|d| d.insert_temp(status_id(), map));
    ctx.request_repaint();
}

/// Remove any published status for `key`.
pub fn clear_status(ctx: &egui::Context, key: &TargetKey) {
    let mut map = ctx.data(|d| d.get_temp::<StatusMap>(status_id())).unwrap_or_default();
    map.remove(key);
    ctx.data_mut(|d| d.insert_temp(status_id(), map));
    ctx.request_repaint();
}

/// Drop cached statuses and view toggles that no longer satisfy `keep` (e.g. scan-excluded mail).
pub fn prune_statuses(ctx: &egui::Context, keep: impl Fn(&TargetKey) -> bool) {
    let mut statuses = ctx.data(|d| d.get_temp::<StatusMap>(status_id())).unwrap_or_default();
    statuses.retain(&keep);
    ctx.data_mut(|d| d.insert_temp(status_id(), statuses));

    let mut toggles = ctx.data(|d| d.get_temp::<ToggleMap>(toggle_id())).unwrap_or_default();
    toggles.retain(&keep);
    ctx.data_mut(|d| d.insert_temp(toggle_id(), toggles));
}

/// Read the current published status for `key`.
pub fn status_for(ctx: &egui::Context, key: &TargetKey) -> Option<TranslationStatus> {
    ctx.data(|d| d.get_temp::<StatusMap>(status_id())).and_then(|map| map.get(key).cloned())
}

/// Forget all temporary translation caches, statuses, toggles and pending clicks (e.g. on lock).
pub fn forget(ctx: &egui::Context) {
    ctx.data_mut(|d| {
        d.remove::<TranslationRequest>(request_id());
        d.remove::<TargetKey>(cancel_id());
        d.remove::<StatusMap>(status_id());
        d.remove::<ToggleMap>(toggle_id());
        d.remove::<CachedAnalysis>(analysis_id());
    });
}

fn analyze(app: &MailApp, ctx: &egui::Context, m: &Arc<Message>) -> Option<CachedAnalysis> {
    let opening = app.session.openings();
    let weak = Arc::downgrade(m);
    if let Some(kept) = ctx.data(|d| d.get_temp::<CachedAnalysis>(analysis_id()))
        && kept.opening == opening
        && kept.message.ptr_eq(&weak)
    {
        return Some(kept);
    }
    let excerpt = extract_source(m)?;
    let detection = if excerpt.has_text { detect_language(&excerpt.subject, &excerpt.body) } else { Detection::Unknown };
    let key = TargetKey { opening, account: m.account, message: m.id, digest: excerpt.digest.clone() };
    let next = CachedAnalysis { message: weak, opening, key, detection, excerpt };
    ctx.data_mut(|d| d.insert_temp(analysis_id(), next.clone()));
    Some(next)
}

fn show_translation_pref(ctx: &egui::Context, place: Place, key: &TargetKey) -> bool {
    // Once a translation is ready after the user opted in, default to showing it until toggled.
    ctx.data(|d| d.get_temp::<ToggleMap>(toggle_id())).and_then(|map| map.get(place, key)).unwrap_or(true)
}

fn set_show_translation_pref(ctx: &egui::Context, place: Place, key: TargetKey, show: bool) {
    let mut map = ctx.data(|d| d.get_temp::<ToggleMap>(toggle_id())).unwrap_or_default();
    map.set(place, key, show);
    ctx.data_mut(|d| d.insert_temp(toggle_id(), map));
}

fn queue_request(ctx: &egui::Context, analysis: &CachedAnalysis, place: Place) {
    set_show_translation_pref(ctx, place, analysis.key.clone(), true);
    let request = TranslationRequest {
        key: analysis.key.clone(),
        subject: analysis.excerpt.subject.clone(),
        body: analysis.excerpt.body.clone(),
        detected: analysis.detection,
        truncated: analysis.excerpt.truncated,
    };
    ctx.data_mut(|d| d.insert_temp(request_id(), request));
    set_status(ctx, analysis.key.clone(), TranslationStatus::Translating);
}

/// Show the reading-pane translation bar and, when toggled on, the translated English message.
///
/// Returns `true` when the translated message was rendered in place of the original body
/// (caller skips `view::show`), or `false` when the original message should be shown.
pub(super) fn show(app: &mut MailApp, ui: &mut Ui, m: &Arc<Message>, place: Place, width: f32) -> bool {
    let ctx = ui.ctx().clone();
    if !host_enabled(&ctx) || !eligible(app, m, place, !app.session.is_decrypted_view(m)) {
        return false;
    }
    let Some(analysis) = analyze(app, &ctx, m) else {
        return false;
    };
    if !analysis.excerpt.has_text {
        return false;
    }

    let status = status_for(&ctx, &analysis.key);
    let t = Tokens::get(&ctx);

    match status {
        Some(TranslationStatus::Translating) => {
            remote::notice(t.blue, &t).show(ui, |ui| {
                ui.set_width((width - 18.0).max(24.0));
                ui.horizontal_wrapped(|ui| {
                    ui.spacing_mut().item_spacing = vec2(8.0, 4.0);
                    ui.spinner();
                    ui.label(egui::RichText::new(tl!("Translating to English…")).font(semibold(12.0)).color(t.text));
                    if widgets::plain_button(ui, tl!("Cancel")).clicked() {
                        ctx.data_mut(|d| d.insert_temp(cancel_id(), analysis.key.clone()));
                        clear_status(&ctx, &analysis.key);
                    }
                });
            });
            ui.add_space(10.0);
            false
        }
        Some(TranslationStatus::Failed(why)) => {
            remote::notice(t.orange, &t).show(ui, |ui| {
                ui.set_width((width - 18.0).max(24.0));
                ui.horizontal_wrapped(|ui| {
                    ui.spacing_mut().item_spacing = vec2(8.0, 4.0);
                    let (r, _) = ui.allocate_exact_size(vec2(16.0, 16.0), Sense::hover());
                    icons::paint(ui.painter(), r.shrink(1.0), "highImportance", t.text, t.orange);
                    ui.label(egui::RichText::new(tl!("Translation failed. Showing original.")).font(semibold(12.0)).color(t.text));
                    let bounded_why: String = why.chars().take(240).collect();
                    if !bounded_why.is_empty() {
                        ui.add(egui::Label::new(egui::RichText::new(bounded_why).font(regular(11.5)).color(t.text_dim)).wrap());
                    }
                    let can_retry = !app.offline() && !analysis.excerpt.has_code;
                    if can_retry && widgets::icon_text_button(ui, "globe", tl!("Try again"), true).clicked() {
                        queue_request(&ctx, &analysis, place);
                    }
                    if widgets::plain_button(ui, tl!("Dismiss")).clicked() {
                        clear_status(&ctx, &analysis.key);
                    }
                });
            });
            ui.add_space(10.0);
            false
        }
        Some(TranslationStatus::Ready(translated)) => {
            let showing_translation = show_translation_pref(&ctx, place, &analysis.key);
            let source_name = translated
                .source_language
                .as_deref()
                .filter(|s| !s.trim().is_empty())
                .map(|s| s.to_owned())
                .or_else(|| analysis.detection.foreign_language().map(|l| tl!(l.label()).to_owned()));
            let heading = if showing_translation {
                match source_name.as_deref() {
                    Some(lang) => crate::i18n::fmt(tl!("Translated from {language} to English"), &[("language", lang)]),
                    None => tl!("Translated to English").to_owned(),
                }
            } else {
                tl!("Showing original message").to_owned()
            };

            remote::notice(t.blue, &t).show(ui, |ui| {
                ui.set_width((width - 18.0).max(24.0));
                ui.horizontal_wrapped(|ui| {
                    ui.spacing_mut().item_spacing = vec2(8.0, 4.0);
                    let (r, _) = ui.allocate_exact_size(vec2(16.0, 16.0), Sense::hover());
                    icons::paint(ui.painter(), r.shrink(1.0), "globe", t.text, t.blue);
                    ui.label(egui::RichText::new(heading).font(semibold(12.0)).color(t.text));
                    let toggle_label = if showing_translation { tl!("Show original") } else { tl!("Show translation") };
                    if widgets::plain_button(ui, toggle_label).clicked() {
                        set_show_translation_pref(&ctx, place, analysis.key.clone(), !showing_translation);
                        ctx.request_repaint();
                    }
                    ui.label(egui::RichText::new(tl!("Original message unchanged")).font(regular(11.5)).color(t.text_dim));
                });
                if showing_translation && translated.truncated {
                    ui.add_space(2.0);
                    ui.add(
                        egui::Label::new(
                            egui::RichText::new(tl!("Showing translated excerpt. Switch to Original to read the full message."))
                                .font(regular(11.5))
                                .color(t.text_dim),
                        )
                        .wrap(),
                    );
                }
            });
            ui.add_space(10.0);

            if showing_translation {
                render_translated_body(app, ui, place, width, &translated, &t);
                true
            } else {
                false
            }
        }
        None => {
            show_offer_bar(app, ui, &ctx, &analysis, place, width, &t);
            false
        }
    }
}

fn show_offer_bar(app: &MailApp, ui: &mut Ui, ctx: &egui::Context, analysis: &CachedAnalysis, place: Place, width: f32, t: &Tokens) {
    match analysis.detection {
        Detection::English => {}
        Detection::Foreign(lang) => {
            remote::notice(t.blue, t).show(ui, |ui| {
                ui.set_width((width - 18.0).max(24.0));
                ui.horizontal_wrapped(|ui| {
                    ui.spacing_mut().item_spacing = vec2(8.0, 4.0);
                    let (r, _) = ui.allocate_exact_size(vec2(16.0, 16.0), Sense::hover());
                    icons::paint(ui.painter(), r.shrink(1.0), "globe", t.text, t.blue);
                    let line = crate::i18n::fmt(tl!("This message appears to be in {language}."), &[("language", tl!(lang.label()))]);
                    ui.add(egui::Label::new(egui::RichText::new(line).font(semibold(12.0)).color(t.text)).wrap());
                    if analysis.excerpt.has_code {
                        ui.add(
                            egui::Label::new(
                                egui::RichText::new(tl!("Translation is disabled because this message may contain a verification code or key."))
                                    .font(regular(11.5))
                                    .color(t.text_dim),
                            )
                            .wrap(),
                        );
                    } else {
                        let ready = !app.offline();
                        let tip = if ready {
                            tl!("Send only the visible text through your server to translate it to English. The original message stays unchanged.")
                        } else {
                            tl!("Work online to translate messages.")
                        };
                        let btn = widgets::icon_text_button(ui, "globe", tl!("Translate to English"), ready).on_hover_text(tip);
                        if ready && btn.clicked() {
                            queue_request(ctx, analysis, place);
                        }
                    }
                });
            });
            ui.add_space(10.0);
        }
        Detection::Unknown => {
            // Avoid cluttering short OTP/code emails whose language is uncertain.
            if analysis.excerpt.has_code {
                return;
            }
            egui::Frame::NONE
                .fill(t.panel)
                .stroke(Stroke::new(1.0, t.border))
                .corner_radius(4.0)
                .inner_margin(egui::Margin { left: 8, right: 8, top: 4, bottom: 4 })
                .show(ui, |ui| {
                    ui.set_width((width - 18.0).max(24.0));
                    ui.horizontal_wrapped(|ui| {
                        ui.spacing_mut().item_spacing = vec2(8.0, 4.0);
                        ui.label(egui::RichText::new(tl!("Language not recognized.")).font(regular(11.5)).color(t.text_dim));
                        let ready = !app.offline();
                        let tip = if ready {
                            tl!("Send only the visible text through your server to translate it to English. The original message stays unchanged.")
                        } else {
                            tl!("Work online to translate messages.")
                        };
                        let btn = widgets::icon_text_button(ui, "globe", tl!("Translate to English"), ready).on_hover_text(tip);
                        if ready && btn.clicked() {
                            queue_request(ctx, analysis, place);
                        }
                    });
                });
            ui.add_space(10.0);
        }
    }
}

fn render_translated_body(app: &mut MailApp, ui: &mut Ui, place: Place, width: f32, translated: &TranslatedMessage, t: &Tokens) {
    if let Some(state) = app.text_selection.state(place) {
        state.no_body();
    }
    egui::Frame::NONE.fill(t.surface).stroke(Stroke::new(1.0, t.border)).corner_radius(5.0).inner_margin(egui::Margin::symmetric(14, 12)).show(
        ui,
        |ui| {
            ui.set_width((width - 28.0).max(24.0));
            if let Some(subject) = translated.subject.as_deref().filter(|s| !s.trim().is_empty()) {
                let bounded_subject: String = subject.chars().take(MAX_TRANSLATED_SUBJECT_CHARS).collect();
                ui.add(egui::Label::new(egui::RichText::new(bounded_subject).font(semibold(15.0)).color(t.text)).wrap().selectable(true));
                ui.add_space(8.0);
                ui.separator();
                ui.add_space(8.0);
            }
            let bounded_body: String = translated.body.chars().take(MAX_TRANSLATED_BODY_CHARS).collect();
            if bounded_body.is_empty() {
                ui.label(egui::RichText::new(tl!("This message has no body text.")).font(regular(13.0)).color(t.text_dim));
            } else {
                ui.add(egui::Label::new(egui::RichText::new(bounded_body).font(regular(13.5)).color(t.text)).wrap().selectable(true));
            }
        },
    );
}

#[cfg(test)]
#[path = "translation_tests.rs"]
mod tests;
