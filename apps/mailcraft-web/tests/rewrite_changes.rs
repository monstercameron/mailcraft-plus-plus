// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

#[path = "../src/rewrite/changes.rs"]
mod changes;

use changes::{Changes, Kind, MAX_DIFF_CELLS, MAX_TOKENS, Part, diff};

fn reconstruct_original(parts: &[Part]) -> String {
    let mut out = String::new();
    for part in parts {
        if part.kind != Kind::Added {
            out.push_str(&part.text);
        }
    }
    out
}

fn reconstruct_rewritten(parts: &[Part]) -> String {
    let mut out = String::new();
    for part in parts {
        if part.kind != Kind::Removed {
            out.push_str(&part.text);
        }
    }
    out
}

fn assert_valid(before: &str, after: &str) -> Changes {
    let result = diff(before, after);
    assert_eq!(reconstruct_original(&result.parts), before, "original reconstruction mismatch");
    assert_eq!(reconstruct_rewritten(&result.parts), after, "rewritten reconstruction mismatch");
    assert_eq!(result.changed, before != after, "changed flag mismatch");
    for part in &result.parts {
        assert!(!part.text.is_empty(), "empty diff part emitted");
    }
    for pair in result.parts.windows(2) {
        if let (Some(a), Some(b)) = (pair.first(), pair.get(1)) {
            assert_ne!(a.kind, b.kind, "adjacent parts with identical kind");
            assert!(!(a.kind == Kind::Added && b.kind == Kind::Removed), "additions must not precede deletions within one changed hunk");
        }
    }
    result
}

#[test]
fn identical_and_empty_inputs() {
    let empty = assert_valid("", "");
    assert!(empty.parts.is_empty());
    assert!(!empty.changed);
    assert!(!empty.fallback);

    let same = assert_valid("Same text.\nSecond line.", "Same text.\nSecond line.");
    assert_eq!(same.parts, vec![Part { kind: Kind::Same, text: "Same text.\nSecond line.".into() }]);
    assert!(!same.changed);
    assert!(!same.fallback);

    let added = assert_valid("", "Brand new text.");
    assert_eq!(added.parts, vec![Part { kind: Kind::Added, text: "Brand new text.".into() }]);
    assert!(added.changed);
    assert!(!added.fallback);

    let removed = assert_valid("Old text.", "");
    assert_eq!(removed.parts, vec![Part { kind: Kind::Removed, text: "Old text.".into() }]);
    assert!(removed.changed);
    assert!(!removed.fallback);
}

#[test]
fn word_replacements_insertions_and_deletions() {
    let replaced = assert_valid("The quick brown fox.", "The fast brown dog.");
    assert!(!replaced.fallback);
    assert_eq!(
        replaced.parts,
        vec![
            Part { kind: Kind::Same, text: "The ".into() },
            Part { kind: Kind::Removed, text: "quick".into() },
            Part { kind: Kind::Added, text: "fast".into() },
            Part { kind: Kind::Same, text: " brown ".into() },
            Part { kind: Kind::Removed, text: "fox".into() },
            Part { kind: Kind::Added, text: "dog".into() },
            Part { kind: Kind::Same, text: ".".into() },
        ]
    );

    let inserted = assert_valid("Please send it.", "Please kindly send it.");
    assert!(!inserted.fallback);
    assert_eq!(
        inserted.parts,
        vec![
            Part { kind: Kind::Same, text: "Please ".into() },
            Part { kind: Kind::Added, text: "kindly ".into() },
            Part { kind: Kind::Same, text: "send it.".into() },
        ]
    );

    let deleted = assert_valid("I really think so.", "I think so.");
    assert!(!deleted.fallback);
    assert_eq!(
        deleted.parts,
        vec![
            Part { kind: Kind::Same, text: "I ".into() },
            Part { kind: Kind::Removed, text: "really ".into() },
            Part { kind: Kind::Same, text: "think so.".into() },
        ]
    );

    let contraction = assert_valid("We don't have time.", "We can't make time.");
    assert!(!contraction.fallback);
    assert_eq!(
        contraction.parts,
        vec![
            Part { kind: Kind::Same, text: "We ".into() },
            Part { kind: Kind::Removed, text: "don't".into() },
            Part { kind: Kind::Added, text: "can't".into() },
            Part { kind: Kind::Same, text: " ".into() },
            Part { kind: Kind::Removed, text: "have".into() },
            Part { kind: Kind::Added, text: "make".into() },
            Part { kind: Kind::Same, text: " time.".into() },
        ]
    );

    let curly = assert_valid("It\u{2019}s ready.", "That\u{2019}s ready.");
    assert!(!curly.fallback);
    assert_eq!(
        curly.parts,
        vec![
            Part { kind: Kind::Removed, text: "It\u{2019}s".into() },
            Part { kind: Kind::Added, text: "That\u{2019}s".into() },
            Part { kind: Kind::Same, text: " ready.".into() },
        ]
    );

    let whole = assert_valid("alpha", "omega");
    assert_eq!(whole.parts, vec![Part { kind: Kind::Removed, text: "alpha".into() }, Part { kind: Kind::Added, text: "omega".into() },]);
}

#[test]
fn exact_whitespace_and_line_endings_preserved() {
    let spaces = assert_valid("  hello   world  ", "  hello world  ");
    assert!(!spaces.fallback);
    assert_eq!(
        spaces.parts,
        vec![
            Part { kind: Kind::Same, text: "  hello".into() },
            Part { kind: Kind::Removed, text: "   ".into() },
            Part { kind: Kind::Added, text: " ".into() },
            Part { kind: Kind::Same, text: "world  ".into() },
        ]
    );

    let crlf = assert_valid("line1\r\nline2\r\n", "line1\nline2\r\n");
    assert!(!crlf.fallback);
    assert_eq!(
        crlf.parts,
        vec![
            Part { kind: Kind::Same, text: "line1".into() },
            Part { kind: Kind::Removed, text: "\r\n".into() },
            Part { kind: Kind::Added, text: "\n".into() },
            Part { kind: Kind::Same, text: "line2\r\n".into() },
        ]
    );

    let tabs_and_nbsp = assert_valid("\tHello\u{00A0}world!\n\nSee you tomorrow.", "\tHello\u{00A0}team!\n\nSee you Monday.");
    assert!(!tabs_and_nbsp.fallback);
    assert!(tabs_and_nbsp.parts.iter().any(|p| p.kind == Kind::Same && p.text == "\tHello\u{00A0}"));
}

#[test]
fn unicode_codepoints_and_emoji_preserved() {
    let scripts = assert_valid(
        "R\u{00E9}sum\u{00E9} for na\u{00EF}ve caf\u{00E9} \u{2014} \u{6771}\u{4EAC} & \u{041A}\u{0438}\u{0457}\u{0432}",
        "R\u{00E9}sum\u{00E9} for clear caf\u{00E9} \u{2014} \u{5927}\u{962A} & \u{041A}\u{0438}\u{0457}\u{0432}",
    );
    assert!(!scripts.fallback);

    let nfd = assert_valid("cafe\u{0301} menu", "cafe\u{0301} list");
    assert_eq!(
        nfd.parts,
        vec![
            Part { kind: Kind::Same, text: "cafe\u{0301} ".into() },
            Part { kind: Kind::Removed, text: "menu".into() },
            Part { kind: Kind::Added, text: "list".into() },
        ]
    );

    let skin_tone = assert_valid("Thanks \u{1F44B}\u{1F3FD} team", "Thanks \u{1F44B}\u{1F3FF} team");
    assert_eq!(
        skin_tone.parts,
        vec![
            Part { kind: Kind::Same, text: "Thanks ".into() },
            Part { kind: Kind::Removed, text: "\u{1F44B}\u{1F3FD}".into() },
            Part { kind: Kind::Added, text: "\u{1F44B}\u{1F3FF}".into() },
            Part { kind: Kind::Same, text: " team".into() },
        ]
    );

    let zwj =
        assert_valid("Great work \u{1F468}\u{200D}\u{1F469}\u{200D}\u{1F467}\u{200D}\u{1F466} today", "Great work \u{1F469}\u{200D}\u{1F4BB} today");
    assert_eq!(
        zwj.parts,
        vec![
            Part { kind: Kind::Same, text: "Great work ".into() },
            Part { kind: Kind::Removed, text: "\u{1F468}\u{200D}\u{1F469}\u{200D}\u{1F467}\u{200D}\u{1F466}".into() },
            Part { kind: Kind::Added, text: "\u{1F469}\u{200D}\u{1F4BB}".into() },
            Part { kind: Kind::Same, text: " today".into() },
        ]
    );

    let flags = assert_valid("Trip to \u{1F1FA}\u{1F1F8} soon", "Trip to \u{1F1EF}\u{1F1F5} soon");
    assert_eq!(
        flags.parts,
        vec![
            Part { kind: Kind::Same, text: "Trip to ".into() },
            Part { kind: Kind::Removed, text: "\u{1F1FA}\u{1F1F8}".into() },
            Part { kind: Kind::Added, text: "\u{1F1EF}\u{1F1F5}".into() },
            Part { kind: Kind::Same, text: " soon".into() },
        ]
    );

    let adjacent_emoji = assert_valid("\u{1F600}\u{1F680}\u{2728}", "\u{1F600}\u{1F389}\u{2728}");
    assert_eq!(
        adjacent_emoji.parts,
        vec![
            Part { kind: Kind::Same, text: "\u{1F600}".into() },
            Part { kind: Kind::Removed, text: "\u{1F680}".into() },
            Part { kind: Kind::Added, text: "\u{1F389}".into() },
            Part { kind: Kind::Same, text: "\u{2728}".into() },
        ]
    );

    let keycap = assert_valid("Step 1\u{FE0F}\u{20E3} done", "Step 2\u{FE0F}\u{20E3} done");
    assert_eq!(
        keycap.parts,
        vec![
            Part { kind: Kind::Same, text: "Step ".into() },
            Part { kind: Kind::Removed, text: "1\u{FE0F}\u{20E3}".into() },
            Part { kind: Kind::Added, text: "2\u{FE0F}\u{20E3}".into() },
            Part { kind: Kind::Same, text: " done".into() },
        ]
    );
}

#[test]
fn large_input_localized_edit_stays_word_diff() {
    let repeated = "word ".repeat(800);
    let before = format!("{repeated}original {repeated}");
    let after = format!("{repeated}revised {repeated}");
    let result = assert_valid(&before, &after);
    assert!(!result.fallback);
    assert_eq!(
        result.parts,
        vec![
            Part { kind: Kind::Same, text: repeated.clone() },
            Part { kind: Kind::Removed, text: "original".into() },
            Part { kind: Kind::Added, text: "revised".into() },
            Part { kind: Kind::Same, text: format!(" {repeated}") },
        ]
    );
}

#[test]
fn fallback_when_cell_budget_exceeded() {
    let count = 300usize;
    assert!((count * 2) * (count * 2) > MAX_DIFF_CELLS);
    let old_body = (0..count).map(|i| format!("old{i}")).collect::<Vec<_>>().join(" ");
    let new_body = (0..count).map(|i| format!("new{i}")).collect::<Vec<_>>().join(" ");
    let before = format!("Header:\n{old_body}\nFooter.");
    let after = format!("Header:\n{new_body}\nFooter.");

    let result = assert_valid(&before, &after);
    assert!(result.fallback);
    assert_eq!(
        result.parts,
        vec![
            Part { kind: Kind::Same, text: "Header:\n".into() },
            Part { kind: Kind::Removed, text: old_body },
            Part { kind: Kind::Added, text: new_body },
            Part { kind: Kind::Same, text: "\nFooter.".into() },
        ]
    );
}

#[test]
fn fallback_when_token_budget_exceeded() {
    let words = MAX_TOKENS / 2 + 128;
    let before = format!("\u{1F389} Start: {}End \u{1F680}", "a ".repeat(words));
    let after = format!("\u{1F389} Start: {}End \u{1F680}", "b ".repeat(words));

    let result = assert_valid(&before, &after);
    assert!(result.fallback);
    assert!(result.parts.first().is_some_and(|p| p.kind == Kind::Same && p.text.starts_with("\u{1F389} Start: ")));
    assert!(result.parts.last().is_some_and(|p| p.kind == Kind::Same && p.text.ends_with("End \u{1F680}")));
}

#[test]
fn edge_cases_punctuation_repeats_and_lone_marks() {
    for (before, after) in [
        ("a", "b"),
        ("a a a", "a a"),
        ("a a", "a a a"),
        ("users' files", "admins' files"),
        ("'quoted'", "\"quoted\""),
        ("\u{200D}", "\u{200D}x"),
        ("\u{0301}abc", "\u{0301}xyz"),
        ("a\rb\r\nc", "a\nb\nc"),
        ("a\u{200D} b", "a\u{200D} c"),
        ("...", "?!"),
    ] {
        let result = assert_valid(before, after);
        assert!(!result.fallback, "unexpected fallback for {before:?} -> {after:?}");
    }
}
