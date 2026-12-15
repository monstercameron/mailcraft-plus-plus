// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Conservative, local preview transformation for the bounded assistant input.
//! No network lookups. The user can inspect and edit the result before sending.

fn local(c: char) -> bool {
    c.is_alphanumeric() || ".!#$%&'*+/=?^_\u{60}{|}~-".contains(c)
}

fn domain(c: char) -> bool {
    c.is_alphanumeric() || matches!(c, '.' | '-' | '_' | '\u{3002}' | '\u{ff0e}')
}

/// The placeholder is at most as long as even the shortest address, so replacing
/// many tiny addresses never truncates the edited text or exceeds the input cap.
pub(super) fn hide_addresses(input: &str) -> Option<String> {
    let mut output = String::with_capacity(input.len());
    let mut remaining = input;
    let mut from = 0;
    while let Some((left, right)) = remaining.get(from..)?.split_once('@') {
        let local_start = if let Some(prefix) = left.strip_suffix('"') {
            let Some((before, _)) = prefix.rsplit_once('"') else {
                from = from.saturating_add(left.len()).saturating_add(1);
                continue;
            };
            before.len()
        } else {
            left.trim_end_matches(local).len()
        };
        let rest = right.trim_start_matches(domain);
        let host = right.get(..right.len().saturating_sub(rest.len()))?.trim_end_matches('.');
        if local_start == left.len() || !host.chars().any(char::is_alphanumeric) {
            from = from.saturating_add(left.len()).saturating_add(1);
            continue;
        }
        output.push_str(remaining.get(..from.saturating_add(local_start))?);
        output.push_str("[…]");
        remaining = right.get(host.len()..)?;
        from = 0;
    }
    if output.is_empty() {
        return None;
    }
    output.push_str(remaining);
    Some(output)
}
