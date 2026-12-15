// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
#[path = "../src/redact_addresses.rs"]
mod redact_addresses;
use redact_addresses::hide_addresses;

#[test]
fn masks_common_addresses_and_preserves_surrounding_text() {
    let input = "From: Ari <ari+event@news.example.org>, mailto:pat@example.org.\n\"Ari Doe\"@example.org; café@example.org!";
    assert_eq!(hide_addresses(input).as_deref(), Some("From: Ari <[…]>, mailto:[…].\n[…]; […]!"));
}

#[test]
fn ignores_mentions_and_never_expands_a_full_input() {
    assert!(hide_addresses("@team on Friday @ 4?").is_none());
    assert_eq!(hide_addresses("@team, x@example.org!").as_deref(), Some("@team, […]!"));
    let input = "a@b ".repeat(3000);
    let masked = hide_addresses(&input).unwrap();
    assert!(masked.chars().count() <= 12_000);
    assert!(!masked.contains('@'));
    assert!(hide_addresses(&masked).is_none());
}
