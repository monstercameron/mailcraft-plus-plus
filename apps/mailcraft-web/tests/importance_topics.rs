// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

#[path = "../src/importance_topics.rs"]
mod importance_topics;

use importance_topics::{matches_topic, terms};

fn strings(items: &[&str]) -> Vec<String> {
    items.iter().map(|s| (*s).to_string()).collect()
}

#[test]
fn extracts_deterministic_normalized_terms() {
    let input = "Subject: Re: Fwd: [External] Pediatrician's annual vaccinations and appointments\n\n\
        Please bring allergy records for quarterly checkups.";

    let first = terms(input);
    let second = terms(input);
    assert_eq!(first, second);
    assert_eq!(first, strings(&["allergy", "annual", "appointment", "bring", "checkup", "pediatrician", "quarterly", "record", "vaccination",]));

    // Conservative plural normalization and idempotence.
    assert_eq!(terms("Allergies and taxes"), strings(&["allergy", "tax"]));
    assert_eq!(terms(&first.join(" ")), first);
}

#[test]
fn filters_noisy_mail_terms_headers_quotes_and_boilerplate() {
    let noisy_email = "From: sender@clinic.example\n\
        To: owner@home.example\n\
        Cc: billing@clinic.example\n\
        Date: Mon, 15 Dec 2026 09:00:00 UTC\n\
        Subject: Important urgent update - please confirm\n\n\
        Hello dear customer, thanks for your quick reply today. Best regards!\n\
        On Sun, Dec 14, 2026, Alex wrote:\n\
        > cardiology referral echocardiogram\n\
        Click here to unsubscribe or manage preferences.\n\
        Confidentiality Notice: This email and any attachments are strictly confidential.\n\
        -- \n\
        Dr. Pat Morgan, Orthopedics Director\n\
        All rights reserved.";

    assert!(terms(noisy_email).is_empty());

    let single_line_with_footer = "Pediatrician vaccination appointment scheduled. \
        Click here to unsubscribe from future alerts.";
    let kept = terms(single_line_with_footer);
    assert!(kept.contains(&"pediatrician".to_string()));
    assert!(kept.contains(&"vaccination".to_string()));
    assert!(kept.contains(&"appointment".to_string()));
    assert!(!kept.contains(&"unsubscribe".to_string()));
    assert!(!kept.contains(&"future".to_string()));
}

#[test]
fn excludes_addresses_links_credentials_numeric_and_long_tokens() {
    let email = "Subject: Payroll withholding filing\n\n\
        Contact payroll.desk@acme.example or <alerts+tax@billing.example.org>.\n\
        Visit https://portal.example.org/payroll/view?session=abc or www.ledger.example.net \
        or pay.example.org or mailto:help@acme.example.\n\
        Secret key: sk-proj-AbCdEf1234567890XyZ ghp_abcdefghijklmnopqrstuv\n\
        Authorization: Bearer velvetfalcon\n\
        Password: amberquartz\n\
        Temporary passcode is cobaltsparrow\n\
        token=crimsonharbor AbCdEfGhIjKl\n\
        Order #9842123 for $1,249.50 on 2026-12-15 at 10:30am (INV-2026-0042, 50%).\n\
        Keep ledger and ignore superlongconcatenatedidentifierblob.";

    let extracted = terms(email);
    for expected in ["filing", "ledger", "payroll", "withholding"] {
        assert!(extracted.iter().any(|t| t == expected), "missing expected term {expected} in {extracted:?}");
    }
    for forbidden in [
        "acme",
        "example",
        "portal",
        "session",
        "velvetfalcon",
        "amberquartz",
        "cobaltsparrow",
        "crimsonharbor",
        "abcdef",
        "abcdefghijkl",
        "ghp",
        "inv",
        "superlongconcatenatedidentifierblob",
    ] {
        assert!(!extracted.iter().any(|t| t == forbidden), "forbidden term {forbidden} leaked into {extracted:?}");
    }
    for term in &extracted {
        assert!(!term.chars().any(|c| c.is_ascii_digit()));
        assert!(!term.contains('@'));
        assert!(!term.contains('/'));
        assert!(!term.contains('='));
        assert!(term.chars().count() <= 22);
    }
}

#[test]
fn caps_large_inputs_and_handles_hostile_text() {
    let mut huge = String::from("Subject: Pediatrician immunization clinic\n\n");
    huge.push_str("Pediatrician immunization clinic schedule. \0 \u{1F4E7} café überweisung.\n");
    for idx in 0usize..700 {
        let a = char::from(b'a' + (idx % 26) as u8);
        let b = char::from(b'a' + ((idx / 26) % 26) as u8);
        huge.push_str(&format!("filler{a}{b} topic{a}{b} "));
        if idx % 20 == 0 {
            huge.push('\n');
        }
    }
    huge.push_str("\ntailmarkeralpha tailmarkerbeta\n");

    let first = terms(&huge);
    let second = terms(&huge);
    assert_eq!(first, second);
    assert!(first.len() <= 10);
    assert!(first.contains(&"pediatrician".to_string()));
    assert!(first.contains(&"immunization".to_string()));
    assert!(first.contains(&"clinic".to_string()));
    assert!(!first.contains(&"tailmarkeralpha".to_string()));
    assert!(!first.contains(&"tailmarkerbeta".to_string()));
}

#[test]
fn matches_topic_requires_overlap_and_positive_proportion() {
    let positive = terms(
        "Subject: Pediatrician annual vaccination appointment\n\n\
         Please bring immunization records to Oakridge clinic.",
    );
    let related = terms("Subject: Oakridge clinic pediatrician vaccination appointment");
    let unrelated = terms("Subject: Dental clinic appointment for cleaning");

    assert!(matches_topic(&positive, &related));
    assert!(!matches_topic(&positive, &unrelated));

    // At least two distinct useful concept terms are required.
    assert!(!matches_topic(&strings(&["mortgage", "escrow"]), &strings(&["mortgage", "gardening"])));
    assert!(!matches_topic(&strings(&["mortgage", "mortgage"]), &strings(&["mortgage", "mortgage"])));
    assert!(!matches_topic(&strings(&["important", "update", "please"]), &strings(&["important", "update", "please"])));
    assert!(!matches_topic(
        &strings(&["https://billing.example.org", "alice@example.org"]),
        &strings(&["https://billing.example.org", "alice@example.org"])
    ));

    // Proportion check: 8-term positive rule needs at least 4 overlapping terms (>= 40%).
    let eight = strings(&["audit", "budget", "escrow", "filing", "ledger", "mortgage", "payroll", "withholding"]);
    assert!(!matches_topic(&eight, &strings(&["audit", "budget", "escrow"])));
    assert!(matches_topic(&eight, &strings(&["audit", "budget", "escrow", "filing"])));

    // 4-term positive rule needs at least 2 overlapping terms (50%).
    let four = strings(&["audit", "filing", "ledger", "payroll"]);
    assert!(!matches_topic(&four, &strings(&["audit", "parking"])));
    assert!(matches_topic(&four, &strings(&["audit", "payroll"])));

    // Defensive normalization of slices passed directly to matches_topic.
    assert!(matches_topic(&strings(&["Pediatricians", "Vaccinations"]), &strings(&["pediatrician", "vaccination"])));

    // Oversized slices are capped deterministically without panicking.
    let mut oversized_pos = Vec::new();
    let mut oversized_cur = Vec::new();
    for idx in 0u8..100 {
        let a = char::from(b'a' + (idx % 26));
        let b = char::from(b'a' + ((idx / 26) % 26));
        let word = format!("topic{a}{b}");
        oversized_pos.push(word.clone());
        oversized_cur.push(word);
    }
    assert!(matches_topic(&oversized_pos, &oversized_cur));
}
