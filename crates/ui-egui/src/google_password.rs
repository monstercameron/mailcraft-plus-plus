// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Validation shared by the Gmail setup form, reconnection dialog and web transport.
/// Google's app password groups may be separated by spaces. Never forward an incomplete entry.
pub fn valid(input: &str) -> bool {
    let mut chars = input.chars().filter(|c| !c.is_whitespace());
    (0..16).all(|_| chars.next().is_some_and(|c| c.is_ascii_alphanumeric())) && chars.next().is_none()
}
