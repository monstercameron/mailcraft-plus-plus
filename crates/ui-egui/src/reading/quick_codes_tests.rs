// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use super::*;

#[test]
fn verification_codes_keep_zeroes_case_and_only_the_digits_of_grouped_numbers() {
    for (subject, body, expected) in [
        ("Verification code", "003971\nExpires in 10 minutes.", "003971"),
        ("Sign in", "Your one-time password is:\n\n003 971", "003971"),
        ("Access", "OTP:003-971.", "003971"),
        ("", "Code: 6371", "6371"),
        ("", "Your single-use code is 811303", "811303"),
        ("", "G-001278 is your verification code", "001278"),
        ("", "Your sign-in code is B7n03Q.", "B7n03Q"),
        ("", "003971 is your verification code.", "003971"),
        ("", "Use 003971 to verify your account.", "003971"),
    ] {
        assert_eq!(scan(subject, body, false), vec![(Kind::Verification, expected.to_owned())], "{body}");
        assert!(contains_message_code(subject, body));
    }
}

#[test]
fn distinct_keys_are_bounded_and_complete() {
    let found = scan("Product key: TEST-42AA-TT29", "Your license key is TEST-42AA-TT29\nOTP: 028541\nYour code: 123456\nYour code: 999999", false);
    assert_eq!(found.len(), 3);
    assert_eq!(scan("", "Product key: DEMO-CODE-TEST", false), vec![(Kind::Product, "DEMO-CODE-TEST".into())]);
    assert_eq!(found[0], (Kind::Product, "TEST-42AA-TT29".to_owned()));
    assert_eq!(found[1], (Kind::Verification, "028541".to_owned()));
}

#[test]
fn older_mail_and_unrelated_numbers_do_not_become_shortcuts() {
    for body in [
        "> Your verification code is 021949",
        "On Monday, Alex wrote:\nVerification code is 021949",
        "-----Original Message-----\nLicense key: TEST-42AA-TT29",
        "From: A Sender\nYour code is 021949",
        "Invoice #123456, total $199.99. Due 2027-04-09.",
        "Order number 123456",
        "Call 555 123 4567",
        "Your code is 2027-04-09",
        "Your code is 20270409",
        "Your code is $1900.00",
        "OTP: +1-555-123-4567",
        "Your code: 555 123 4567",
        "Verify at https://example.org/login?code=123456",
        "OTP: 123\u{202e}456",
        "Code review 123456",
        "Product key: $(do-nothing)",
        "OTP: xyz;123456",
        "Your code is 123456/../7890",
    ] {
        assert!(scan("Re: Your code is 021949", body, false).is_empty(), "{body}");
    }
}

#[test]
fn sharing_guard_checks_quoted_text_and_fails_closed_on_oversize() {
    assert!(contains_code("> Your verification code is 012345"));
    assert!(contains_code("Private key follows"));
    assert!(contains_code(&"é".repeat(LIMIT)));
    assert!(scan("", &format!("{}éOTP: 123456", "a".repeat(LIMIT - 1)), false).is_empty());
    assert!(scan("", &format!("{} OTP: 123456798143", "a".repeat(LIMIT - 11)), false).is_empty());
    assert!(!contains_code("Your order 930112 ships Thursday."));
}

#[test]
fn verification_age_tracks_display_boundaries() {
    for (elapsed, label, delay) in [
        (0, "Just now", 60),
        (59, "Just now", 1),
        (60, "1 minute ago", 60),
        (3599, "59 minutes ago", 1),
        (3600, "1 hour ago", 3600),
        (86399, "23 hours ago", 1),
        (86400, "1 day ago", 86400),
        (172801, "2 days ago", 86399),
    ] {
        assert_eq!(verification_age(Kind::Verification, 1000, 1000 + elapsed), Some((label.to_string(), delay)));
    }
}

#[test]
fn product_and_unknown_dates_never_get_verification_age() {
    assert_eq!(verification_age(Kind::Product, 10, 20), None);
    for received in [i64::MIN, -1, 0, 21, i64::MAX] {
        assert_eq!(verification_age(Kind::Verification, received, 20), None);
    }
}
