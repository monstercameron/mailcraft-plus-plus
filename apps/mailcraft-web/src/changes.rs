// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Keep an unchanged prefix and suffix of the current revision. Offsets are bytes,
//! so the middle can start in a UTF-8 character. Only the reassembled JSON is decoded.
pub fn delta<'a>(base: &[u8], next: &'a [u8]) -> (usize, usize, &'a [u8]) {
    let start = base.iter().zip(next).take_while(|(a, b)| a == b).count();
    let end = base.iter().rev().zip(next.iter().rev()).take(base.len().min(next.len()) - start).take_while(|(a, b)| a == b).count();
    (start, end, next.get(start..next.len() - end).unwrap_or_default())
}
