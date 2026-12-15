// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Minimize automatically shared content locally. Only used for bounded message excerpts.

use crate::redact_addresses;

#[cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]
pub fn sender_domain(email: &str) -> String {
    let Some((local, host)) = email.trim().rsplit_once('@') else { return String::new() };
    if local.is_empty()
        || local.contains('@')
        || host.len() > 253
        || !host.contains('.')
        || host.split('.').any(|label| {
            label.is_empty()
                || label.len() > 63
                || label.starts_with('-')
                || label.ends_with('-')
                || !label.bytes().all(|c| c.is_ascii_alphanumeric() || c == b'-')
        })
    {
        return String::new();
    }
    host.to_ascii_lowercase()
}

// Replace long runs of digits (including grouped payment card and account numbers)
// without dropping ordinary amounts, dates or short order numbers.
fn mask_long_numbers(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    let mut start = None;
    let mut end = 0;
    let mut digits = 0;
    let mut copied = 0;
    for (offset, ch) in text.char_indices().chain(std::iter::once((text.len(), '\n'))) {
        if ch.is_ascii_digit() {
            start.get_or_insert(offset);
            digits += 1;
            end = offset.saturating_add(1);
        } else if !matches!(ch, ' ' | '-' | '\u{a0}' | '\u{202f}') {
            if let Some(first) = start.take()
                && digits >= 13
            {
                out.push_str(text.get(copied..first).unwrap_or_default());
                out.push_str("[…]");
                copied = end;
            }
            digits = 0;
        }
    }
    out.push_str(text.get(copied..).unwrap_or_default());
    out
}

fn is_bidi_or_invisible(c: char) -> bool {
    matches!(
        c,
        '\u{00AD}'
            | '\u{034F}'
            | '\u{061C}'
            | '\u{180E}'
            | '\u{200B}'
            | '\u{200E}'..='\u{200F}'
            | '\u{202A}'..='\u{202E}'
            | '\u{2060}'..='\u{2064}'
            | '\u{2066}'..='\u{2069}'
            | '\u{FEFF}'
            | '\u{E0000}'..='\u{E007F}'
    )
}

// Recognizable provider credentials can be short or all letters.
fn looks_like_secret(part: &str) -> bool {
    const PREFIXES: &[&str] = &[
        "sk_live_",
        "sk_test_",
        "rk_live_",
        "rk_test_",
        "whsec_",
        "github_pat_",
        "ghp_",
        "gho_",
        "ghu_",
        "ghs_",
        "ghr_",
        "glpat-",
        "xoxb-",
        "xoxp-",
        "xoxa-",
        "xoxr-",
        "xoxs-",
        "aiza",
        "hf_",
        "npm_",
        "pypi-",
        "sk-",
        "akia",
        "asia",
        "eyj",
    ];
    if part.len() >= 16 && PREFIXES.iter().any(|p| part.starts_with(p)) {
        return true;
    }
    part.len() >= 32 && part.bytes().all(|c| c.is_ascii_alphanumeric() || b"_-.:+/=".contains(&c)) && part.bytes().any(|c| c.is_ascii_digit())
}

/// Best-effort masking of common links, addresses and labeled credentials.
/// The caller checks for message codes on the original before invoking this.
pub fn minimize(text: &str) -> String {
    let clean: String = text.chars().filter(|&c| !is_bidi_or_invisible(c) && (!c.is_control() || c.is_whitespace())).collect();
    let clean = redact_addresses::hide_addresses(&clean).unwrap_or(clean);
    let clean = mask_long_numbers(&clean);
    let mut out = String::with_capacity(clean.len());
    let mut next = false;
    let mut after_api = false;
    for word in clean.split_inclusive(char::is_whitespace) {
        let token = word.trim_end();
        if token.is_empty() {
            out.push_str(word);
            continue;
        }
        let lower = token.to_ascii_lowercase();
        let part = lower.trim_start_matches(['(', '[', '<', '"', '\'']);
        let key = part.split([':', '=']).next().unwrap_or_default().trim_matches(['"', '\'']);
        let labelled = matches!(
            key,
            "password"
                | "passwd"
                | "secret"
                | "token"
                | "access_token"
                | "api_key"
                | "api-key"
                | "apikey"
                | "authorization"
                | "otp"
                | "passcode"
                | "passphrase"
        ) || (after_api && key == "key");
        let link = lower.contains("://")
            || lower.contains("www.")
            || lower.contains("mailto:")
            || lower.contains('@')
            || (lower.contains('.') && lower.contains('/'));
        let opaque = looks_like_secret(part.trim_end_matches([')', ']', '>', '"', ',', ';']));
        if next || link || opaque || (labelled && part.contains([':', '='])) || part.starts_with("bearer") {
            out.push_str("[…]");
        } else {
            out.push_str(token);
        }
        next = part == "bearer"
            || (labelled && (!part.contains([':', '=']) || part.ends_with([':', '='])))
            || (next && matches!(part, ":" | "=" | "is" | "basic"));
        after_api = part == "api";
        out.push_str(word.get(token.len()..).unwrap_or_default());
    }
    out
}

/// Keep broad function hints for classification without leaking a mailbox or plus tag.
/// Only fixed words can be emitted. Unknown senders do not acquire a guessed role.
#[cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]
pub fn sender_role(email: &str) -> &'static str {
    let Some((local, _)) = email.trim().rsplit_once('@') else { return "unknown" };
    let mailbox = local.split('+').next().unwrap_or_default().to_ascii_lowercase();
    match mailbox.as_str() {
        "noreply" | "no-reply" | "do-not-reply" | "donotreply" | "notifications" | "updates" => "automated",
        "jobs" | "careers" | "recruiting" | "recruitment" | "talent" => "recruiting",
        "accounts" | "invoices" | "receipts" | "billing" | "payments" => "billing",
        "security" | "account-security" | "auth" => "security",
        "help" | "support" | "customerservice" | "customer-service" => "support",
        "orders" | "shipping" | "delivery" => "orders",
        "newsletter" | "news" | "digest" => "newsletter",
        "marketing" | "deals" | "offers" | "sales" => "promotions",
        _ => "unknown",
    }
}

/// Reject invisible embedding/override controls in generated content before preview or Apply.
/// Ordinary RTL text and script-specific joining marks remain valid.
pub fn safe_response(text: &str) -> bool {
    text.chars()
        .all(|ch| !(ch.is_control() && !matches!(ch, '\r' | '\n' | '\t') || matches!(ch, '\u{fffc}'|'\u{202a}'..='\u{202e}'|'\u{2066}'..='\u{2069}')))
}
