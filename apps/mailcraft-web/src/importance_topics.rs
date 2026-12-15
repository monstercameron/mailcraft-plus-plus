// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Narrow, deterministic topic extraction and matching for owner importance feedback.

use std::collections::{BTreeMap, BTreeSet};

const MAX_INPUT_CHARS: usize = 8_192;
const MAX_LINES: usize = 256;
const MAX_RAW_CHUNKS: usize = 1_024;
const MAX_RAW_CHUNK_CHARS: usize = 48;
const MAX_CANDIDATES: usize = 256;
const MAX_TERMS: usize = 10;
const MAX_MATCH_INPUT: usize = 64;
const MAX_MATCH_TERMS: usize = 32;
const MIN_TERM_CHARS: usize = 3;
const MAX_TERM_CHARS: usize = 22;
const MIN_OVERLAP: usize = 2;
const PROPORTION_NUM: usize = 2;
const PROPORTION_DEN: usize = 5;

const SKIP_HEADER_PREFIXES: &[&str] = &[
    "from:",
    "to:",
    "cc:",
    "bcc:",
    "sent:",
    "date:",
    "reply-to:",
    "message-id:",
    "delivered-to:",
    "return-path:",
    "list-unsubscribe:",
    "x-mailer:",
    "mime-version:",
    "content-type:",
];

const BOILERPLATE_PHRASES: &[&str] = &[
    "unsubscribe",
    "manage preferences",
    "email preferences",
    "notification settings",
    "update your preferences",
    "opt out",
    "opt-out",
    "view in browser",
    "view this email in your browser",
    "view online",
    "sent from my ",
    "do not reply",
    "don't reply",
    "no-reply",
    "noreply",
    "automated message",
    "auto-generated",
    "automatically generated",
    "confidentiality notice",
    "privileged and confidential",
    "strictly confidential",
    "intended solely for",
    "this email and any attachments",
    "please consider the environment",
    "all rights reserved",
    "privacy policy",
    "terms of service",
    "terms of use",
    "terms and conditions",
    "you are receiving this email",
    "you received this email",
    "why did i get this",
    "safe senders list",
];

const URL_PREFIXES: &[&str] = &["http:", "https:", "mailto:", "tel:", "ftp:", "www.", "cid:", "data:", "file:"];

const COMMON_TLDS: &[&str] = &[
    "com", "org", "net", "edu", "gov", "mil", "int", "io", "co", "ai", "app", "dev", "me", "us", "uk", "ca", "de", "fr", "au", "eu", "nl", "ch",
    "jp", "in", "es", "it", "se", "no", "info", "biz", "xyz", "site", "online", "store", "cloud", "example", "invalid", "test",
];

const SECRET_PREFIXES: &[&str] = &[
    "sk-",
    "pk-",
    "rk-",
    "ghp_",
    "gho_",
    "ghu_",
    "ghs_",
    "ghr_",
    "github_pat_",
    "glpat-",
    "xoxb-",
    "xoxp-",
    "xoxa-",
    "xoxs-",
    "akia",
    "asia",
    "aiza",
    "eyj",
    "ya29.",
    "sq0",
    "shpat_",
    "npm_",
    "pypi-",
    "hf_",
    "whsec_",
    "pk_live_",
    "sk_live_",
    "sk_test_",
];

const BARE_SECRET_CUES: &[&str] = &["password", "passcode", "passphrase", "secret", "token", "otp", "pin", "apikey", "api-key", "credential"];

const COLON_SECRET_CUES: &[&str] = &[
    "password",
    "passcode",
    "passphrase",
    "secret",
    "token",
    "otp",
    "pin",
    "apikey",
    "api-key",
    "credential",
    "credentials",
    "authorization",
    "code",
    "key",
];

/// Strictly sorted ASCII lowercase list of common English, mail, calendar, and credential noise terms.
const STOPWORDS: &[&str] = &[
    "about",
    "above",
    "account",
    "across",
    "action",
    "after",
    "afternoon",
    "again",
    "against",
    "aint",
    "alert",
    "all",
    "almost",
    "alone",
    "along",
    "already",
    "also",
    "although",
    "always",
    "among",
    "and",
    "another",
    "any",
    "anybody",
    "anyone",
    "anything",
    "anywhere",
    "apikey",
    "apr",
    "april",
    "are",
    "aren",
    "arent",
    "around",
    "asap",
    "ask",
    "asked",
    "asking",
    "asks",
    "attached",
    "attachment",
    "attn",
    "aug",
    "august",
    "auth",
    "automated",
    "automatic",
    "available",
    "back",
    "bcc",
    "bearer",
    "because",
    "been",
    "before",
    "being",
    "below",
    "best",
    "between",
    "biz",
    "body",
    "both",
    "browser",
    "bst",
    "but",
    "bye",
    "came",
    "can",
    "cannot",
    "cant",
    "cdt",
    "cest",
    "cet",
    "check",
    "cheers",
    "click",
    "code",
    "com",
    "company",
    "confidential",
    "confirm",
    "confirmation",
    "contact",
    "copy",
    "copyright",
    "corp",
    "could",
    "couldn",
    "couldnt",
    "credential",
    "cst",
    "customer",
    "date",
    "day",
    "days",
    "dear",
    "dec",
    "december",
    "detail",
    "did",
    "didn",
    "didnt",
    "direct",
    "disclaimer",
    "disclosure",
    "dissemination",
    "does",
    "doesn",
    "doesnt",
    "doing",
    "done",
    "dont",
    "down",
    "draft",
    "during",
    "each",
    "edt",
    "edu",
    "either",
    "else",
    "email",
    "enough",
    "est",
    "eta",
    "etc",
    "even",
    "evening",
    "ever",
    "every",
    "everybody",
    "everyone",
    "everything",
    "example",
    "ext",
    "external",
    "feb",
    "february",
    "feedback",
    "few",
    "find",
    "first",
    "follow",
    "following",
    "footer",
    "for",
    "forward",
    "forwarded",
    "free",
    "fri",
    "friday",
    "from",
    "further",
    "fwd",
    "fyi",
    "get",
    "gets",
    "getting",
    "give",
    "given",
    "gmbh",
    "gmt",
    "good",
    "got",
    "gov",
    "great",
    "greeting",
    "had",
    "hadn",
    "hadnt",
    "happy",
    "has",
    "hasn",
    "hasnt",
    "have",
    "haven",
    "havent",
    "having",
    "header",
    "hed",
    "hello",
    "help",
    "her",
    "here",
    "hereby",
    "hers",
    "herself",
    "hey",
    "him",
    "himself",
    "his",
    "hope",
    "hour",
    "how",
    "however",
    "hrs",
    "html",
    "http",
    "https",
    "important",
    "inbox",
    "inc",
    "info",
    "information",
    "intended",
    "into",
    "isn",
    "isnt",
    "ist",
    "item",
    "its",
    "itself",
    "ive",
    "jan",
    "january",
    "jul",
    "july",
    "jun",
    "june",
    "just",
    "keep",
    "kind",
    "kindly",
    "know",
    "last",
    "latest",
    "least",
    "less",
    "let",
    "lets",
    "like",
    "likely",
    "link",
    "list",
    "little",
    "llc",
    "login",
    "long",
    "look",
    "ltd",
    "madam",
    "made",
    "mail",
    "mailbox",
    "mailing",
    "mailto",
    "make",
    "making",
    "manage",
    "many",
    "mar",
    "march",
    "may",
    "maybe",
    "mdt",
    "member",
    "message",
    "might",
    "min",
    "mins",
    "minute",
    "miss",
    "mon",
    "monday",
    "month",
    "more",
    "morning",
    "most",
    "mrs",
    "msg",
    "msgs",
    "mst",
    "much",
    "must",
    "mustnt",
    "myself",
    "name",
    "near",
    "need",
    "needed",
    "neednt",
    "neither",
    "net",
    "never",
    "new",
    "news",
    "newsletter",
    "next",
    "night",
    "none",
    "nor",
    "noreply",
    "not",
    "note",
    "nothing",
    "notice",
    "notification",
    "nov",
    "november",
    "now",
    "oct",
    "october",
    "off",
    "often",
    "once",
    "one",
    "ones",
    "online",
    "only",
    "open",
    "opt",
    "org",
    "original",
    "other",
    "otp",
    "otps",
    "our",
    "ours",
    "ourselves",
    "out",
    "over",
    "own",
    "page",
    "part",
    "passcode",
    "passphrase",
    "password",
    "pdt",
    "per",
    "perhaps",
    "pin",
    "pins",
    "plc",
    "please",
    "pls",
    "plz",
    "post",
    "preference",
    "privacy",
    "privileged",
    "prof",
    "profile",
    "prohibited",
    "pst",
    "pty",
    "put",
    "question",
    "quick",
    "quite",
    "rather",
    "read",
    "really",
    "receive",
    "received",
    "receiving",
    "recipient",
    "ref",
    "refs",
    "regard",
    "reminder",
    "reply",
    "request",
    "requested",
    "required",
    "reserved",
    "response",
    "right",
    "said",
    "same",
    "sat",
    "saturday",
    "saw",
    "say",
    "saying",
    "says",
    "sec",
    "second",
    "secret",
    "secs",
    "see",
    "seem",
    "seen",
    "sees",
    "self",
    "send",
    "sender",
    "sending",
    "sent",
    "sep",
    "sept",
    "september",
    "service",
    "setting",
    "several",
    "shall",
    "she",
    "should",
    "shouldn",
    "shouldnt",
    "show",
    "sign",
    "signin",
    "since",
    "sincerely",
    "sir",
    "site",
    "some",
    "somebody",
    "someone",
    "something",
    "sometimes",
    "soon",
    "sorry",
    "special",
    "status",
    "still",
    "subject",
    "subscription",
    "such",
    "summary",
    "sun",
    "sunday",
    "support",
    "sure",
    "system",
    "take",
    "taken",
    "tba",
    "tbd",
    "team",
    "tell",
    "term",
    "text",
    "than",
    "thank",
    "that",
    "thats",
    "the",
    "their",
    "theirs",
    "them",
    "themselves",
    "then",
    "there",
    "theres",
    "these",
    "they",
    "theyd",
    "theyll",
    "theyre",
    "theyve",
    "thing",
    "think",
    "this",
    "those",
    "though",
    "three",
    "through",
    "thu",
    "thur",
    "thurs",
    "thursday",
    "thus",
    "thx",
    "time",
    "today",
    "token",
    "tomorrow",
    "tonight",
    "too",
    "toward",
    "trademark",
    "try",
    "tue",
    "tues",
    "tuesday",
    "two",
    "unauthorized",
    "under",
    "unless",
    "unsubscribe",
    "unsubscribed",
    "until",
    "update",
    "updated",
    "upon",
    "urgent",
    "url",
    "urls",
    "use",
    "used",
    "user",
    "uses",
    "using",
    "utc",
    "verification",
    "verify",
    "very",
    "via",
    "view",
    "visit",
    "want",
    "wanted",
    "warm",
    "warmly",
    "was",
    "wasn",
    "wasnt",
    "way",
    "ways",
    "web",
    "website",
    "wed",
    "wednesday",
    "week",
    "welcome",
    "well",
    "were",
    "weren",
    "werent",
    "weve",
    "what",
    "whats",
    "when",
    "where",
    "whether",
    "which",
    "while",
    "who",
    "whom",
    "whose",
    "why",
    "will",
    "wish",
    "wishing",
    "with",
    "within",
    "without",
    "won",
    "wont",
    "would",
    "wouldn",
    "wouldnt",
    "write",
    "wrote",
    "www",
    "year",
    "yes",
    "yesterday",
    "yet",
    "you",
    "youd",
    "youll",
    "your",
    "youre",
    "yours",
    "yourself",
    "yourselves",
    "youve",
];

#[derive(Clone, Copy, PartialEq, Eq)]
enum LineAction<'a> {
    Stop,
    Skip,
    Process(&'a str),
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum SecretExpect {
    None,
    AfterCue,
    Value,
}

/// Extracts a bounded, deterministic, normalized list of topic concept terms from email text.
#[cfg(test)]
pub fn terms(input: &str) -> Vec<String> {
    let mut out = ranked_terms(input);
    out.sort();
    out
}

pub fn ranked_terms(input: &str) -> Vec<String> {
    let bounded = truncate_chars(input, MAX_INPUT_CHARS);
    let mut counts: BTreeMap<String, (usize, usize)> = BTreeMap::new();
    let mut chunk_seen: usize = 0;
    let mut term_pos: usize = 0;

    for raw_line in bounded.lines().take(MAX_LINES) {
        if chunk_seen >= MAX_RAW_CHUNKS {
            break;
        }
        let line = match classify_line(raw_line) {
            LineAction::Stop => break,
            LineAction::Skip => continue,
            LineAction::Process(content) => content,
        };
        let mut expect = SecretExpect::None;
        for chunk in line.split_whitespace() {
            if chunk_seen >= MAX_RAW_CHUNKS {
                break;
            }
            chunk_seen = chunk_seen.saturating_add(1);

            if let Some(next_expect) = secret_cue_expectation(chunk) {
                expect = next_expect;
                continue;
            }
            match expect {
                SecretExpect::Value => {
                    if is_secret_connector(chunk) {
                        continue;
                    }
                    expect = SecretExpect::None;
                    continue;
                }
                SecretExpect::AfterCue => {
                    if is_secret_connector(chunk) {
                        expect = SecretExpect::Value;
                        continue;
                    }
                    expect = SecretExpect::None;
                }
                SecretExpect::None => {}
            }

            if !chunk_is_clean(chunk) {
                continue;
            }
            let core = trim_outer_punct(chunk);
            if core.is_empty() {
                continue;
            }
            for piece in core.split(|c: char| !c.is_alphabetic() && c != '\'' && c != '\u{2019}') {
                let Some(term) = normalize_piece(piece) else {
                    continue;
                };
                if let Some(entry) = counts.get_mut(&term) {
                    entry.0 = entry.0.saturating_add(1);
                } else if counts.len() < MAX_CANDIDATES {
                    counts.insert(term, (1, term_pos));
                }
                term_pos = term_pos.saturating_add(1);
            }
        }
    }

    let mut ranked: Vec<(String, usize, usize)> = counts.into_iter().map(|(term, (count, first_pos))| (term, count, first_pos)).collect();
    ranked.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| a.2.cmp(&b.2)).then_with(|| a.0.cmp(&b.0)));
    ranked.truncate(MAX_TERMS);
    ranked.into_iter().map(|(term, _, _)| term).collect()
}

/// Checks whether `current` narrowly matches a learned `positive` topic rule.
///
/// Requires at least two useful concept terms to overlap and at least 40% of the
/// useful concept terms in `positive`.
pub fn matches_topic(positive: &[String], current: &[String]) -> bool {
    let pos = normalize_term_slice(positive);
    if pos.len() < MIN_OVERLAP {
        return false;
    }
    let cur = normalize_term_slice(current);
    if cur.len() < MIN_OVERLAP {
        return false;
    }
    let overlap = pos.iter().filter(|term| cur.contains(*term)).count();
    overlap >= MIN_OVERLAP && overlap.saturating_mul(PROPORTION_DEN) >= pos.len().saturating_mul(PROPORTION_NUM)
}

fn normalize_term_slice(raw: &[String]) -> BTreeSet<String> {
    let mut out = BTreeSet::new();
    for item in raw.iter().take(MAX_MATCH_INPUT) {
        if out.len() >= MAX_MATCH_TERMS {
            break;
        }
        let trimmed = item.trim();
        if trimmed.is_empty() || trimmed.chars().any(char::is_whitespace) {
            continue;
        }
        if !chunk_is_clean(trimmed) {
            continue;
        }
        let core = trim_outer_punct(trimmed);
        if core.is_empty() || !core.chars().all(|c| c.is_alphabetic() || c == '\'' || c == '\u{2019}') {
            continue;
        }
        if let Some(term) = normalize_piece(core) {
            out.insert(term);
        }
    }
    out
}

fn truncate_chars(input: &str, max_chars: usize) -> &str {
    match input.char_indices().nth(max_chars) {
        Some((idx, _)) => input.get(..idx).unwrap_or(input),
        None => input,
    }
}

fn classify_line(raw_line: &str) -> LineAction<'_> {
    let trimmed = raw_line.trim();
    if trimmed.is_empty() {
        return LineAction::Skip;
    }
    if raw_line == "-- " || trimmed == "--" {
        return LineAction::Stop;
    }
    if trimmed.starts_with('>') {
        return LineAction::Skip;
    }
    if (trimmed.starts_with('-') && (find_ascii_ci(trimmed, "original message").is_some() || find_ascii_ci(trimmed, "forwarded message").is_some()))
        || starts_with_ascii_ci(trimmed, "begin forwarded message")
    {
        return LineAction::Stop;
    }
    if starts_with_ascii_ci(trimmed, "on ") && ends_with_ascii_ci(trimmed, "wrote:") {
        return LineAction::Skip;
    }
    if starts_with_ascii_ci(trimmed, "subject:") {
        let rest = trimmed.split_once(':').map_or("", |(_, after)| after).trim();
        return match trim_boilerplate(rest) {
            Some(kept) if !kept.is_empty() => LineAction::Process(kept),
            _ => LineAction::Skip,
        };
    }
    if SKIP_HEADER_PREFIXES.iter().any(|prefix| starts_with_ascii_ci(trimmed, prefix)) {
        return LineAction::Skip;
    }
    match trim_boilerplate(trimmed) {
        Some(kept) if !kept.is_empty() => LineAction::Process(kept),
        _ => LineAction::Skip,
    }
}

fn trim_boilerplate(line: &str) -> Option<&str> {
    let earliest = BOILERPLATE_PHRASES.iter().filter_map(|phrase| find_ascii_ci(line, phrase)).min();
    let Some(idx) = earliest else {
        return Some(line);
    };
    let prefix = line.get(..idx)?;
    let cut =
        [prefix.rfind(". "), prefix.rfind("! "), prefix.rfind("? "), prefix.rfind('|'), prefix.rfind('\u{2014}')].into_iter().flatten().max()?;
    let kept = prefix.get(..cut)?.trim();
    if kept.is_empty() { None } else { Some(kept) }
}

fn secret_cue_expectation(chunk: &str) -> Option<SecretExpect> {
    let trimmed = chunk.trim_matches(|c: char| matches!(c, '(' | ')' | '[' | ']' | '{' | '}' | '<' | '>' | '"' | '\'' | ',' | ';' | '.'));
    if trimmed.is_empty() {
        return None;
    }
    if trimmed.eq_ignore_ascii_case("bearer") {
        return Some(SecretExpect::Value);
    }
    let has_colon_cue = trimmed
        .strip_suffix(':')
        .or_else(|| trimmed.strip_suffix('='))
        .is_some_and(|stem| COLON_SECRET_CUES.iter().any(|cue| stem.eq_ignore_ascii_case(cue)));
    if has_colon_cue {
        return Some(SecretExpect::Value);
    }
    if BARE_SECRET_CUES.iter().any(|cue| trimmed.eq_ignore_ascii_case(cue)) {
        return Some(SecretExpect::AfterCue);
    }
    None
}

fn is_secret_connector(chunk: &str) -> bool {
    chunk == ":" || chunk == "=" || chunk.eq_ignore_ascii_case("is")
}

fn chunk_is_clean(chunk: &str) -> bool {
    if chunk.chars().count() > MAX_RAW_CHUNK_CHARS {
        return false;
    }
    if chunk.chars().any(|c| c.is_control() || c.is_ascii_digit()) || chunk.contains('=') {
        return false;
    }
    let core = trim_outer_punct(chunk);
    if core.is_empty() || core.contains('@') {
        return false;
    }
    if looks_like_url_or_domain(core) || looks_like_secret_token(core) {
        return false;
    }
    true
}

fn trim_outer_punct(chunk: &str) -> &str {
    chunk.trim_matches(|c: char| !c.is_alphabetic() && c != '@' && c != '/' && c != '\\')
}

fn looks_like_url_or_domain(core: &str) -> bool {
    if core.contains("://") || core.starts_with('/') || core.contains('\\') {
        return true;
    }
    if URL_PREFIXES.iter().any(|prefix| starts_with_ascii_ci(core, prefix)) {
        return true;
    }
    let slash_count = core.bytes().filter(|&b| b == b'/').count();
    if slash_count >= 2 {
        return true;
    }
    let host = core.split('/').next().unwrap_or(core);
    if !host.contains('.') || host.starts_with('.') || host.ends_with('.') {
        return false;
    }
    if !host.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'.') {
        return false;
    }
    let Some(tld) = host.rsplit('.').next() else {
        return false;
    };
    if tld.len() < 2 || !tld.bytes().all(|b| b.is_ascii_alphabetic()) {
        return false;
    }
    COMMON_TLDS.iter().any(|known| tld.eq_ignore_ascii_case(known)) || (slash_count == 1 && tld.len() <= 6)
}

fn looks_like_secret_token(core: &str) -> bool {
    if core.contains('=') || core.contains('_') || core.contains('+') {
        return true;
    }
    if SECRET_PREFIXES.iter().any(|prefix| starts_with_ascii_ci(core, prefix)) {
        return true;
    }
    has_suspicious_mixed_case(core)
}

fn has_suspicious_mixed_case(token: &str) -> bool {
    let mut transitions: usize = 0;
    let mut prev_lower = false;
    let mut char_count: usize = 0;
    for ch in token.chars() {
        char_count = char_count.saturating_add(1);
        if ch.is_ascii_uppercase() && prev_lower {
            transitions = transitions.saturating_add(1);
        }
        prev_lower = ch.is_ascii_lowercase();
    }
    transitions >= 2 || (transitions >= 1 && char_count >= 14)
}

fn normalize_piece(piece: &str) -> Option<String> {
    let trimmed = piece.trim_matches(['\'', '\u{2019}']);
    if trimmed.is_empty() {
        return None;
    }
    let stripped = trimmed
        .strip_suffix("'s")
        .or_else(|| trimmed.strip_suffix("'S"))
        .or_else(|| trimmed.strip_suffix("\u{2019}s"))
        .or_else(|| trimmed.strip_suffix("\u{2019}S"))
        .unwrap_or(trimmed);

    let mut lowered = String::with_capacity(stripped.len());
    for ch in stripped.chars() {
        if ch == '\'' || ch == '\u{2019}' {
            continue;
        }
        if !ch.is_alphabetic() {
            return None;
        }
        for low in ch.to_lowercase() {
            lowered.push(low);
        }
    }

    let len = lowered.chars().count();
    if !(MIN_TERM_CHARS..=MAX_TERM_CHARS).contains(&len) {
        return None;
    }
    if is_stopword(&lowered) {
        return None;
    }
    let normalized = singularize(&lowered);
    let norm_len = normalized.chars().count();
    if !(MIN_TERM_CHARS..=MAX_TERM_CHARS).contains(&norm_len) {
        return None;
    }
    if is_stopword(&normalized) {
        return None;
    }
    Some(normalized)
}

fn singularize(word: &str) -> String {
    if !word.is_ascii() || word.len() < 5 || matches!(word, "series" | "species") {
        return word.to_string();
    }
    if let Some(stem) = word.strip_suffix("ies") {
        return format!("{stem}y");
    }
    let strip_es = word.ends_with("sses") || word.ends_with("shes") || word.ends_with("ches") || word.ends_with("xes") || word.ends_with("zes");
    if let Some(stem) = strip_es.then(|| word.strip_suffix("es")).flatten() {
        return stem.to_string();
    }
    let keep_s =
        word.ends_with("ss") || word.ends_with("us") || word.ends_with("is") || word.ends_with("as") || word.ends_with("os") || word.ends_with("ics");
    if let Some(stem) = (!keep_s).then(|| word.strip_suffix('s')).flatten() {
        return stem.to_string();
    }
    word.to_string()
}

fn is_stopword(word: &str) -> bool {
    STOPWORDS.binary_search(&word).is_ok()
}

fn starts_with_ascii_ci(haystack: &str, prefix: &str) -> bool {
    haystack.as_bytes().get(..prefix.len()).is_some_and(|head| head.eq_ignore_ascii_case(prefix.as_bytes()))
}

fn ends_with_ascii_ci(haystack: &str, suffix: &str) -> bool {
    let Some(start) = haystack.len().checked_sub(suffix.len()) else {
        return false;
    };
    haystack.as_bytes().get(start..).is_some_and(|tail| tail.eq_ignore_ascii_case(suffix.as_bytes()))
}

fn find_ascii_ci(haystack: &str, needle: &str) -> Option<usize> {
    let h = haystack.as_bytes();
    let n = needle.as_bytes();
    if n.is_empty() || n.len() > h.len() {
        return None;
    }
    h.windows(n.len()).position(|w| w.eq_ignore_ascii_case(n))
}
