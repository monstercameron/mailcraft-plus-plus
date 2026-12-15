// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Standalone, statically linked Rust matcher for the Docker reader.
//! One bounded batch on stdin, one byte per candidate on stdout. No credentials,
//! sender addresses, body data, mailbox writes or network requests.
#![forbid(unsafe_code)]
#![deny(clippy::unwrap_used, clippy::expect_used, clippy::panic)]
#[allow(dead_code)]
mod ai_privacy;
mod importance_match;
mod importance_topics;
#[allow(dead_code)]
#[path = "../../../crates/model/src/quick_codes.rs"]
mod quick_codes;
mod redact_addresses;
use std::io::{self, Read, Write};

fn project(line: &str) -> bool {
    let mut fields = line.split('\t');
    let Some(subject) = fields.next() else {
        return false;
    };
    if quick_codes::contains_code(subject) {
        return false;
    }
    let words = importance_topics::ranked_terms(&ai_privacy::minimize(&subject.chars().take(300).collect::<String>()));
    let mut rules = Vec::new();
    for encoded in fields.take(128) {
        let (positive, topic) = match encoded.as_bytes().first() {
            Some(b'+') => (true, &encoded[1..]),
            Some(b'-') => (false, &encoded[1..]),
            _ => return false,
        };
        let broad = topic == "*";
        let terms = topic.split_whitespace().take(9).map(str::to_owned).collect::<Vec<_>>();
        rules.push((positive, broad, terms));
    }
    importance_match::best(&words, rules.iter().map(|(positive, broad, terms)| (*positive, *broad, terms.as_slice()))).unwrap_or(false)
}

fn main() -> io::Result<()> {
    let mut data = String::new();
    io::stdin().take((4 << 20) + 1).read_to_string(&mut data)?;
    if data.len() > 4 << 20 {
        return Err(io::ErrorKind::InvalidInput.into());
    }
    let results: Vec<_> = data.lines().map(|line| u8::from(project(line))).collect();
    io::stdout().write_all(&results)
}
