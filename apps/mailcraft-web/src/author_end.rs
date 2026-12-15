// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
pub(crate) fn author_end(plain: &str, signature: Option<usize>) -> usize {
    let markers = mailcraft_i18n::Lang::ALL.map(|lang| lang.t("-----Original Message-----"));
    let mut pos = 0;
    for raw in plain.split_inclusive('\n') {
        let line = raw.trim();
        if signature.is_some_and(|s| pos >= s)
            || line == "--"
            || line.starts_with('>')
            || line.starts_with("From:")
            || (line.starts_with("On ") && line.ends_with("wrote:"))
            || line.trim_matches('-').trim().eq_ignore_ascii_case("Forwarded message")
            || markers.contains(&line)
        {
            break;
        }
        pos += raw.chars().count();
    }
    signature.map_or(pos, |s| pos.min(s))
}
