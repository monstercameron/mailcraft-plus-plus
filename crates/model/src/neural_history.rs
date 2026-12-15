// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Durable progress record for older Gmail neural filtering across pages, pauses and restarts.
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, HashSet};

use crate::Id;

/// Maximum unfinished historical UIDs held in the mailbox record at once.
pub const MAX_HISTORY_PENDING: usize = 32;
/// Maximum messages requested per bounded Go index batch.
pub const HISTORY_BATCH: usize = 32;
/// Maximum retry backoff delay (15 minutes), matching incoming queue backoff.
pub const MAX_WAIT: u64 = 900_000;
/// Pause automatic history processing after 3 consecutive failures (3s -> 9s -> 27s).
pub const PAUSE_DELAY: u64 = 27_000;
/// Maximum Inbox page index supported by the web shell (`0..=499`).
pub const MAX_PAGE: usize = 499;

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum HistoryRange {
    #[default]
    Days7,
    Days30,
    Days90,
    Days365,
    All,
}

impl HistoryRange {
    pub const ALL: [Self; 5] = [Self::Days7, Self::Days30, Self::Days90, Self::Days365, Self::All];

    pub fn short_label(self) -> &'static str {
        match self {
            Self::Days7 => "7 days",
            Self::Days30 => "30 days",
            Self::Days90 => "90 days",
            Self::Days365 => "365 days",
            Self::All => "All",
        }
    }

    pub fn label(self) -> &'static str {
        match self {
            Self::Days7 => "Last 7 days",
            Self::Days30 => "Last 30 days",
            Self::Days90 => "Last 90 days",
            Self::Days365 => "Last 365 days",
            Self::All => "All Gmail Inbox",
        }
    }

    pub fn days(self) -> Option<i64> {
        match self {
            Self::Days7 => Some(7),
            Self::Days30 => Some(30),
            Self::Days90 => Some(90),
            Self::Days365 => Some(365),
            Self::All => None,
        }
    }

    /// Inclusive UTC Unix timestamp lower bound in seconds; `0` means no date bound (`All`).
    pub fn cutoff(self, now_secs: i64) -> i64 {
        self.days().map_or(0, |d| now_secs.saturating_sub(d.saturating_mul(86_400)).max(1))
    }

    /// Frozen inclusive `[since, until]` UTC Unix timestamp window (seconds).
    /// Returns `(0, 0)` for `All`; finite ranges exclude future-dated mail (`date > until`).
    pub fn window(self, now_secs: i64) -> (i64, i64) {
        match self.days() {
            Some(d) => {
                let until = now_secs.max(1);
                let since = until.saturating_sub(d.saturating_mul(86_400)).max(1);
                (since, until)
            }
            None => (0, 0),
        }
    }
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum HistoryState {
    #[default]
    Running,
    Paused,
    Completed,
}

#[derive(Clone, Copy, Default, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct HistoryRetry {
    pub due: u64,
    pub delay: u64,
}

impl HistoryRetry {
    pub fn fail(&mut self, now: u64) {
        self.delay = self.delay.max(1000).saturating_mul(3).min(MAX_WAIT);
        self.due = now.saturating_add(self.delay);
    }

    pub fn reset(&mut self) {
        self.due = 0;
        self.delay = 0;
    }
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct HistoryCursor {
    pub date: i64,
    pub uid: u32,
}

impl HistoryCursor {
    /// Whether `self` comes strictly after `other` in date-descending, UID-descending order.
    pub fn is_after(self, other: Self) -> bool {
        self.date < other.date || (self.date == other.date && self.uid < other.uid)
    }
}

fn is_zero_i64(n: &i64) -> bool {
    *n == 0
}

#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct HistoryRun {
    pub account: Id,
    pub epoch: u32,
    pub range: HistoryRange,
    /// Inclusive UTC Unix timestamp lower bound (seconds); `0` means no lower bound (`All`).
    pub since: i64,
    /// Inclusive UTC Unix timestamp upper bound (seconds); `0` means no upper bound (`All`).
    #[serde(default, skip_serializing_if = "is_zero_i64")]
    pub until: i64,
    /// Exclusive upper cursor in date-descending, UID-descending order.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<HistoryCursor>,
    /// Current 0-based Inbox page being processed.
    pub page: usize,
    pub state: HistoryState,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub pause_reason: String,
    pub total: u32,
    pub checked: u32,
    pub filed: u32,
    pub junk: u32,
    pub skipped: u32,
    /// Unfinished UIDs from the current bounded batch awaiting evaluation or retry.
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub pending: BTreeMap<u32, HistoryRetry>,
}

impl HistoryRun {
    pub fn start(account: Id, epoch: u32, range: HistoryRange, since: i64, until: i64, total: u32) -> Self {
        let since = since.max(0);
        let until = until.max(0);
        Self {
            account,
            epoch,
            range,
            since,
            until: if since > 0 && until > 0 { until.max(since) } else { until },
            cursor: None,
            page: 0,
            state: HistoryState::Running,
            pause_reason: String::new(),
            total,
            checked: 0,
            filed: 0,
            junk: 0,
            skipped: 0,
            pending: BTreeMap::new(),
        }
    }

    pub fn matches(&self, account: Id, epoch: u32) -> bool {
        self.account == account && self.epoch == epoch && epoch != 0
    }

    pub fn is_running(&self) -> bool {
        self.state == HistoryState::Running
    }

    pub fn is_paused(&self) -> bool {
        self.state == HistoryState::Paused
    }

    pub fn is_completed(&self) -> bool {
        self.state == HistoryState::Completed
    }

    pub fn room(&self) -> usize {
        MAX_HISTORY_PENDING.saturating_sub(self.pending.len()).min(HISTORY_BATCH)
    }

    pub fn has_retry_waiting(&self) -> bool {
        self.pending.values().any(|r| r.delay > 0)
    }

    pub fn enqueue_batch(&mut self, uids: &[u32], next_cursor: Option<HistoryCursor>) -> usize {
        let mut added = 0;
        let mut truncated = false;
        for &uid in uids {
            if uid == 0 {
                continue;
            }
            if !self.pending.contains_key(&uid) {
                if self.pending.len() >= MAX_HISTORY_PENDING {
                    truncated = true;
                    break;
                }
                self.pending.insert(uid, HistoryRetry::default());
                added += 1;
            }
        }
        if !truncated
            && let Some(next) = next_cursor
            && next.uid != 0
            && self.cursor.is_none_or(|cur| next.is_after(cur))
        {
            self.cursor = Some(next);
        }
        added
    }

    pub fn due(&self, now: u64, running: &HashSet<u32>, limit: usize) -> Vec<u32> {
        if !self.is_running() || limit == 0 {
            return Vec::new();
        }
        self.pending.iter().filter(|(uid, r)| !running.contains(uid) && r.due <= now).map(|(uid, _)| *uid).take(limit).collect()
    }

    pub fn retry(&mut self, uid: u32, now: u64) -> Option<u64> {
        let r = self.pending.get_mut(&uid)?;
        r.fail(now);
        Some(r.delay)
    }

    pub fn reset_retry(&mut self, uid: u32) {
        if let Some(r) = self.pending.get_mut(&uid) {
            r.reset();
        }
    }

    pub fn finish(&mut self, uid: u32) -> bool {
        self.pending.remove(&uid).is_some()
    }

    pub fn record_outcome(&mut self, uid: u32, filed: bool, junk: bool) -> bool {
        if !self.finish(uid) {
            return false;
        }
        self.checked = self.checked.saturating_add(1);
        if junk {
            self.junk = self.junk.saturating_add(1);
        } else if filed {
            self.filed = self.filed.saturating_add(1);
        }
        true
    }

    pub fn record_skip(&mut self, uid: u32) -> bool {
        if !self.finish(uid) {
            return false;
        }
        self.skipped = self.skipped.saturating_add(1);
        true
    }

    pub fn pause(&mut self, reason: impl Into<String>) {
        if self.state != HistoryState::Completed {
            self.state = HistoryState::Paused;
            self.pause_reason = reason.into().chars().take(240).collect();
        }
    }

    pub fn resume(&mut self) {
        if self.state == HistoryState::Paused {
            self.state = HistoryState::Running;
            self.pause_reason.clear();
            for retry in self.pending.values_mut() {
                retry.reset();
            }
        }
    }

    pub fn complete(&mut self) {
        self.pending.clear();
        self.state = HistoryState::Completed;
        self.pause_reason.clear();
    }

    pub fn processed_count(&self) -> u32 {
        self.checked.saturating_add(self.skipped)
    }

    pub fn fraction(&self) -> f32 {
        if self.is_completed() {
            1.0
        } else if self.total == 0 {
            0.0
        } else {
            (self.processed_count() as f32 / self.total as f32).clamp(0.0, 1.0)
        }
    }

    /// Enforce invariants when loading an untrusted or older mailbox snapshot.
    pub fn clamp(&mut self) {
        self.since = self.since.max(0);
        self.until = self.until.max(0);
        if self.since > 0 && self.until > 0 && self.until < self.since {
            self.until = self.since;
        }
        self.page = self.page.min(MAX_PAGE);
        self.pending.remove(&0);
        while self.pending.len() > MAX_HISTORY_PENDING {
            let Some(&last) = self.pending.keys().next_back() else { break };
            self.pending.remove(&last);
        }
        if self.pause_reason.chars().count() > 240 {
            self.pause_reason = self.pause_reason.chars().take(240).collect();
        }
    }
}
