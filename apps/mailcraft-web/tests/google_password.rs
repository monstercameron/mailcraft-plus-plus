// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
#[path = "../../../crates/ui-egui/src/google_password.rs"]
mod google_password;

#[test]
fn groups_are_optional_but_all_sixteen_characters_are_required() {
    assert!(google_password::valid("abcd efgh ijkl mnop"));
    assert!(google_password::valid("abcdefghijklmnop"));
    assert!(google_password::valid("  abcd\u{2009}efgh\u{a0}ijkl mnop\n"));
    for invalid in ["", "password", "abcdefghijklmn", "abcdefghijklmnopq", "abcd efgh ijkl mno!", "abcd efgh ijkl mno\0"] {
        assert!(!google_password::valid(invalid));
    }
}
