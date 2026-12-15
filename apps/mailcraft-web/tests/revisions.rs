// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
// Run with rustc --edition 2024 --test apps/mailcraft-web/tests/revisions.rs.
#[path = "../src/changes.rs"]
mod changes;

#[test]
fn patches_round_trip_even_when_a_unicode_scalar_splits() {
    let values = ["", "a", "a reply", "reply", "😃", "😇", "São Paulo", "São Paulo 😀", "identical", "{\"part\":123}"];
    for a in values {
        for b in values {
            let (prefix, suffix, patch) = changes::delta(a.as_bytes(), b.as_bytes());
            assert!(prefix + suffix <= a.len().min(b.len()));
            let mut restored = a.as_bytes()[..prefix].to_vec();
            restored.extend_from_slice(patch);
            restored.extend_from_slice(&a.as_bytes()[a.len() - suffix..]);
            assert_eq!(restored, b.as_bytes());
            if a == b {
                assert!(patch.is_empty());
            }
        }
    }
}
