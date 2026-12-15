// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Per-Inbox retry ledger. A scan advances only after accounting for every UID in its page.
//! In-flight jobs remain pending on disk, so reopening can resume interrupted work.
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, HashSet};

pub const PARALLEL: usize = 10;
pub const PAGE: usize = 32;
pub const MAX_QUEUE: usize = 256;
pub const MAX_WAIT: u64 = 900_000;
#[derive(Clone, Copy, Default, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Retry {
    pub due: u64,
    pub delay: u64,
}
impl Retry {
    pub fn fail(&mut self, now: u64) {
        self.delay = self.delay.max(1000).saturating_mul(3).min(MAX_WAIT);
        self.due = now.saturating_add(self.delay);
    }
}
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Queue {
    pub account: u64,
    pub epoch: u32,
    pub start: u32,
    pub through: u32,
    pub pending: BTreeMap<u32, Retry>,
}
impl Queue {
    pub fn new((account, epoch, start): (u64, u32, u32)) -> Self {
        Self { account, epoch, start, through: start, pending: BTreeMap::new() }
    }
    pub fn scope(&self) -> (u64, u32, u32) {
        (self.account, self.epoch, self.start)
    }
    pub fn room(&self) -> usize {
        MAX_QUEUE.saturating_sub(self.pending.len()).min(PAGE)
    }
    pub fn observe(&mut self, uid: u32, eligible: bool) -> bool {
        if uid <= self.through {
            return false;
        }
        if eligible {
            if self.room() == 0 {
                return false;
            }
            self.pending.entry(uid).or_default();
        }
        self.through = uid;
        true
    }
    pub fn due(&self, now: u64, running: &HashSet<u32>) -> Vec<u32> {
        self.pending
            .iter()
            .filter(|(uid, r)| !running.contains(uid) && r.due <= now)
            .map(|(uid, _)| *uid)
            .take(PARALLEL.saturating_sub(running.len()))
            .collect()
    }
    pub fn retry(&mut self, uid: u32, now: u64) {
        if let Some(r) = self.pending.get_mut(&uid) {
            r.fail(now);
        }
    }
    pub fn finish(&mut self, uid: u32) -> bool {
        self.pending.remove(&uid).is_some()
    }
}
