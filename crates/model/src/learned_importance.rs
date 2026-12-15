// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Local importance is independent of MIME priority, follow-up flags and Gmail.
use crate::Id;
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;

pub const MAX_RULES: usize = 128;
pub const MAX_MARKS: usize = 32_768;

#[derive(Clone, Default, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct LearnedImportance {
    #[serde(deserialize_with = "crate::load_limit::capped_map")]
    pub marks: BTreeMap<Id, Mark>,
    #[serde(deserialize_with = "crate::load_limit::capped_vec")]
    pub rules: Vec<Example>,
}

#[derive(Clone, Default, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct Mark {
    pub important: bool,
    pub manual: bool,
    pub reason: String,
}

#[derive(Clone, Default, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct Example {
    pub message: Id,
    pub account: Id,
    pub epoch: u32,
    pub after: u32,
    pub sender: String,
    pub important: bool,
    pub reason: String,
    pub sender_only: bool,
    #[serde(deserialize_with = "crate::load_limit::capped_vec")]
    pub terms: Vec<String>,
}

impl LearnedImportance {
    pub fn is_empty(&self) -> bool {
        self.marks.is_empty() && self.rules.is_empty()
    }
    pub fn important(&self, id: Id) -> bool {
        self.marks.get(&id).is_some_and(|m| m.important)
    }
    pub fn manual(&mut self, id: Id, important: bool) -> bool {
        if id == 0 || (self.marks.len() >= MAX_MARKS && !self.marks.contains_key(&id)) {
            return false;
        }
        // A correction stops the old lesson immediately, even if offline.
        self.rules.retain(|e| e.message != id);
        self.marks.insert(id, Mark { important, manual: true, reason: String::new() });
        true
    }
    pub fn teach(&mut self, example: Example) -> bool {
        let Some(mark) = self.marks.get_mut(&example.message) else { return false };
        if !mark.manual
            || mark.important != example.important
            || example.sender.is_empty()
            || example.sender.len() > 320
            || example.account == 0
            || (!example.sender_only && !(2..=8).contains(&example.terms.len()))
            || example.terms.iter().any(|t| t.len() > 100 || t.is_empty())
            || example.reason.chars().count() > 200
        {
            return false;
        }
        mark.reason = example.reason.clone();
        self.rules.retain(|r| r.message != example.message);
        self.rules.truncate(MAX_RULES - 1);
        self.rules.insert(0, example);
        true
    }
    pub fn apply(&mut self, id: Id, rule: &Example) -> bool {
        if id == 0 || self.marks.len() >= MAX_MARKS || self.marks.contains_key(&id) {
            return false;
        }
        self.marks.insert(id, Mark { important: rule.important, manual: false, reason: rule.reason.chars().take(200).collect() });
        true
    }
}
