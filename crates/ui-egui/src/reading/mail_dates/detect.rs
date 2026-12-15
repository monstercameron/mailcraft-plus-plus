// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Bounded English date recognition. Relative dates are pinned to the message,
//! never to the day the owner comes back to it.
use mailcraft_time::{Date, DateTime, Weekday, Zone, parse_month, parse_time};

#[cfg(test)]
#[path = "detect_tests.rs"]
mod tests;

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Found {
    pub start: DateTime,
    pub all_day: bool,
    pub source: String,
}

fn word(s: &str) -> &str {
    s.trim_matches(|c: char| ",.?!:;()[]{}<>\"'".contains(c))
}

fn day(s: &str) -> Option<u8> {
    let n = word(s).trim_end_matches(|c: char| c.is_ascii_alphabetic());
    if !(1..=2).contains(&n.len()) {
        return None;
    }
    let suffix = word(s).get(n.len()..)?;
    if !["", "st", "nd", "rd", "th"].iter().any(|a| suffix.eq_ignore_ascii_case(a)) {
        return None;
    }
    n.parse().ok()
}

fn date(tokens: &[&str], base: Option<Date>, prior: &str) -> Option<(Date, usize)> {
    let first = word(tokens.first()?);
    if first.len() > 32 {
        return None;
    }
    if first.len() == 10 && first.contains('-') {
        return Some((Date::parse_iso(first)?, 1));
    }
    if first.contains('/') {
        let mut parts = first.split('/');
        let (a, b, y) = (parts.next()?.parse::<u8>().ok()?, parts.next()?.parse::<u8>().ok()?, parts.next()?);
        if parts.next().is_some() || y.len() != 4 || a <= 12 && b <= 12 && a != b {
            return None;
        }
        let (m, d) = if a > 12 { (b, a) } else { (a, b) };
        return Some((Date::new(y.parse().ok()?, m, d)?, 1));
    }
    if first.eq_ignore_ascii_case("tomorrow") {
        return Some((base?.add_days(1), 1));
    }
    if first.eq_ignore_ascii_case("today") {
        return Some((base?, 1));
    }
    let second = word(tokens.get(1).copied().unwrap_or_default());
    if let Some(w) = Weekday::parse(first) {
        // "Friday, June 4" is a single date. Bare weekday mentions are
        // too noisy unless followed by a clock or a scheduling cue.
        if parse_month(second).is_some() || day(second).is_some() && tokens.get(2).is_some_and(|s| parse_month(word(s)).is_some()) {
            return None;
        }
        if !["by", "on", "until", "this", "next", "due", "before", "for"].iter().any(|s| prior.eq_ignore_ascii_case(s))
            && !second.eq_ignore_ascii_case("at")
            && !second.contains(':')
            && !second.to_ascii_lowercase().ends_with("pm")
            && !second.to_ascii_lowercase().ends_with("am")
        {
            return None;
        }
        let anchor = base?;
        let delta = (i64::from(w.index()) - i64::from(anchor.weekday().index())).rem_euclid(7);
        return Some((anchor.add_days(if delta == 0 && prior.eq_ignore_ascii_case("next") { 7 } else { delta }), 1));
    }
    let (m, d) = if let Some(m) = parse_month(first) { (m, day(second)?) } else { (parse_month(second)?, day(first)?) };
    let third = word(tokens.get(2).copied().unwrap_or_default());
    if third.len() == 4 && third.bytes().all(|c| c.is_ascii_digit()) {
        return Some((Date::new(third.parse().ok()?, m, d)?, 3));
    }
    let anchor = base?;
    // Do not silently roll a stale date into next year. Only infer a
    // rollover across a nearby New Year.
    let y = anchor.year + i32::from(anchor.month >= 10 && m <= 3);
    Some((Date::new(y, m, d)?, 2))
}

fn at_clock(date: Date, tail: &[&str], here: Zone) -> Option<DateTime> {
    let tail =
        if tail.first().is_some_and(|s| ["at", "by", "from", "@"].iter().any(|k| word(s).eq_ignore_ascii_case(k))) { tail.get(1..)? } else { tail };
    let first = word(tail.first()?);
    let mut next = 1;
    let clock = first.to_ascii_lowercase().replace("a.m", "am").replace("p.m", "pm");
    let second = word(tail.get(1).copied().unwrap_or_default()).to_ascii_lowercase().replace('.', "");
    let (h, m, s) = match clock.as_str() {
        "noon" => (12, 0, 0),
        "midnight" => (0, 0, 0),
        _ if matches!(second.as_str(), "am" | "pm") => {
            next = 2;
            parse_time(&format!("{clock}{second}"))?
        }
        _ if clock.contains(':') || clock.ends_with("am") || clock.ends_with("pm") => parse_time(&clock)?,
        _ => return None,
    };
    let start = DateTime::new(date, h, m, s)?;
    let label = word(tail.get(next).copied().unwrap_or_default());
    let source = match label.to_ascii_uppercase().as_str() {
        "ET" => Zone::named("America/New_York")?,
        "PT" => Zone::named("America/Los_Angeles")?,
        "CT" => Zone::named("America/Chicago")?,
        "MT" => Zone::named("America/Denver")?,
        "EST" => Zone::fixed(-300)?,
        "EDT" => Zone::fixed(-240)?,
        "PST" => Zone::fixed(-480)?,
        "PDT" => Zone::fixed(-420)?,
        "UTC" | "GMT" | "Z" => Zone::UTC,
        _ if (label.starts_with(['+', '-']) && label.len() > 1)
            || label.contains('/')
            || label.to_ascii_uppercase().starts_with("UTC")
            || label.to_ascii_uppercase().starts_with("GMT") =>
        {
            Zone::named(label)?
        }
        // Ambiguous abbreviations, e.g. IST or CST: only suggest the date.
        _ if (2..=5).contains(&label.len()) && label.bytes().all(|c| c.is_ascii_uppercase()) => return None,
        _ => here,
    };
    let instant = source.instant(start);
    (source.wall(instant) == start).then(|| here.wall(instant))
}

pub fn scan(subject: &str, body: &str, sent: i64, now: i64, here: Zone) -> Vec<Found> {
    let mut out: Vec<Found> = Vec::new();
    let base = (sent > 0).then(|| here.wall(sent).date);
    let today = here.wall(now).date;
    for input in [subject, body] {
        let bounded = input.get(..input.floor_char_boundary(input.len().min(16 * 1024))).unwrap_or_default();
        for line in bounded.lines().map(str::trim) {
            if line.starts_with('>') || line.is_empty() {
                continue;
            }
            let lower = line.to_ascii_lowercase();
            if lower.starts_with("-----original message")
                || lower.starts_with("---------- forwarded message")
                || lower.starts_with("from:")
                || lower.starts_with("on ") && lower.ends_with("wrote:")
                || line == "--"
            {
                break;
            }
            let tokens: Vec<_> = line.split_whitespace().take(512).collect();
            let mut i = 0;
            while let Some(tail) = tokens.get(i..)
                && let Some(token) = tail.first()
            {
                let prior = i.checked_sub(1).and_then(|n| tokens.get(n)).map_or("", |s| word(s));
                let iso = word(token);
                let (start, all_day, n) = if iso.as_bytes().get(10).is_some_and(|c| matches!(c, b'T' | b't'))
                    && let Some((wall, offset)) = mailcraft_time::parse_iso(iso)
                {
                    (offset.map_or(wall, |off| here.wall(wall.to_timestamp(off))), false, 1)
                } else if let Some((date, n)) = date(tail, base, prior) {
                    let clock = at_clock(date, tail.get(n..).unwrap_or_default(), here);
                    (clock.unwrap_or_else(|| DateTime::at_midnight(date)), clock.is_none(), n)
                } else {
                    i += 1;
                    continue;
                };
                let first = i.saturating_sub(4);
                i += n;
                let future = if all_day { start.date > today } else { here.instant(start) > now };
                if !future {
                    continue;
                }
                if today.days_until(start.date) > 366 * 5
                    || out.iter().any(|f| f.start == start && f.all_day == all_day || all_day && f.start.date == start.date)
                {
                    continue;
                }
                if !all_day {
                    out.retain(|f| !f.all_day || f.start.date != start.date)
                }
                // Keep the date in view even after a long tracking URL.
                let context = tokens
                    .get(first..(i + 6).min(tokens.len()))
                    .unwrap_or_default()
                    .iter()
                    .map(|word| if word.len() > 48 { "..." } else { *word })
                    .collect::<Vec<_>>()
                    .join(" ");
                let source = context.chars().take(320).collect();
                out.push(Found { start, all_day, source });
                if out.len() == 5 {
                    return out;
                }
            }
        }
    }
    out
}
