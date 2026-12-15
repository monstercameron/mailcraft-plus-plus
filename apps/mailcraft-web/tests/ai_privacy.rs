// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
#[path = "../src/ai_privacy.rs"]
mod ai_privacy;
#[path = "../src/redact_addresses.rs"]
mod redact_addresses;
use ai_privacy::*;

#[test]
fn masks_automated_mail_content_locally_and_preserves_prose() {
    let input = "Invoice for Friday at 10:30\nPay 24.99 to <alice@example.org> via HTTPS://example.org/p?id=tracking next week.";
    let minimized = minimize(input);
    assert!(minimized.contains("Invoice for Friday at 10:30\nPay 24.99"));
    assert!(minimized.contains("next week."));
    for secret in ["alice", "example.org", "tracking"] {
        assert!(!minimized.contains(secret));
    }
    assert_eq!(minimize(&minimized), minimized);
}
#[test]
fn masks_labeled_secrets_and_card_like_numbers() {
    for input in [
        "password: hidden",
        "password is hidden",
        "token=hidden",
        "Bearer hidden",
        "api key: hidden",
        "https://host/?t=hidden",
        "www.example.org/hidden",
        "api_key = hidden",
        "Bearer\u{200b} hidden",
    ] {
        assert!(!minimize(input).contains("hidden"), "{input}");
    }
    let prefix = ["gh", "p_"].concat();
    let value = format!("{prefix}{}", "x".repeat(22));
    assert!(!minimize(&value).contains(&value));
    for input in ["4111-1111-1111-1111", "4111111111111111", "4111 1111 1111 1111"] {
        assert!(!minimize(input).contains("4111"), "{input}");
    }
}
#[test]
fn sending_domain_and_fixed_role_only() {
    assert_eq!(sender_domain("support+case@MAIL.example.org"), "mail.example.org");
    assert_eq!(sender_role("support+case@MAIL.example.org"), "support");
    assert_eq!(sender_role("person+case@example.org"), "unknown");
    for input in ["@example.org", "a@b@c.example", "person@host.example/name", "x@bad host.example", "no address"] {
        assert_eq!(sender_domain(input), "");
    }
}
#[test]
fn reject_deceptive_control_characters_in_model_answers() {
    assert!(safe_response("Mail\r\n\t\u{0645}\u{0631}\u{062d}\u{0628}\u{0627}"));
    for text in ["a\0b", "a\u{1b}b", "a\u{202d}b", "a\u{2066}b", "a\u{fffc}b"] {
        assert!(!safe_response(text));
    }
}
