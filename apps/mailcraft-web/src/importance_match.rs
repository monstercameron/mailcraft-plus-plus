// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Shared by the web trainer and the read-only mobile projection.
use crate::importance_topics::matches_topic;

// Don't let shared template words turn a receipt into a failed payment,
// or a cancellation into a confirmed appointment.
fn outcome(term: &str) -> Option<&'static str> {
    match term {
        "failed" | "failure" | "declined" | "rejected" | "denied" | "unsuccessful" => Some("failure"),
        "approved" | "accepted" | "succeeded" | "successful" | "paid" | "completed" | "receipt" => Some("success"),
        "cancelled" | "canceled" | "cancellation" => Some("cancelled"),
        "overdue" | "delinquent" | "unpaid" => Some("overdue"),
        "deadline" | "due" => Some("due"),
        "rescheduled" | "postponed" => Some("rescheduled"),
        _ => None,
    }
}

#[cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]
pub fn select_terms(valid: &[String], preferred: &[String]) -> Vec<String> {
    let mut result = if preferred.len() >= 2 { preferred.to_vec() } else { valid.iter().take(3).cloned().collect() };
    for signal in valid.iter().filter(|t| outcome(t).is_some()) {
        if !result.contains(signal) {
            if result.len() >= 4 {
                if let Some(i) = result.iter().rposition(|t| outcome(t).is_none()) {
                    result.remove(i);
                } else {
                    break;
                }
            }
            result.push(signal.clone());
        }
    }
    result.sort();
    result
}

/// Inputs arrive newest first. Prefer a complete topic match, then more
/// supporting terms. Keep the newest decision when evidence is identical.
pub fn best<'a, T>(incoming: &[String], choices: impl Iterator<Item = (T, bool, &'a [String])>) -> Option<T> {
    let mut winner = None;
    let mut best = None;
    for (value, broad, topic) in choices {
        let score = if broad {
            (0, 0)
        } else {
            if !(2..=8).contains(&topic.len()) {
                continue;
            }
            // Require at least two independent concepts. Synonyms of the same
            // outcome are a single signal even if the message repeats them.
            let mut evidence = incoming.to_vec();
            let mut concepts = std::collections::BTreeSet::new();
            let mut missing = false;
            for word in topic {
                if let Some(signal) = outcome(word) {
                    if !incoming.iter().any(|t| outcome(t) == Some(signal)) {
                        missing = true;
                        break;
                    }
                    if !evidence.contains(word) {
                        evidence.push(word.clone());
                    }
                }
                if evidence.contains(word) {
                    concepts.insert(outcome(word).unwrap_or(word.as_str()));
                }
            }
            if missing || concepts.len() < 2 || !matches_topic(topic, &evidence) {
                continue;
            }
            let hits = concepts.len();
            (hits * 100 / topic.len(), hits)
        };
        if best.is_none_or(|prior| score > prior) {
            best = Some(score);
            winner = Some(value);
        }
    }
    winner
}
