// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! The same guard applies to header-only rows, hydrated MIME, and local detectors.
use mailcraft_model::{Address, Message};
use serde::{Deserialize, Serialize};
use std::collections::BTreeSet;

#[derive(Default, Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(transparent)]
pub struct ScanExclusions(BTreeSet<String>);

impl ScanExclusions {
    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }
    pub fn addresses(&self) -> impl ExactSizeIterator<Item = &str> {
        self.0.iter().map(String::as_str)
    }
    pub fn add(&mut self, input: &str) -> Result<(), &'static str> {
        let address = input.trim().to_lowercase();
        if address.len() > 320
            || address.chars().any(|c| c.is_control() || matches!(c, ',' | ';' | '<' | '>' | '*'))
            || address.matches('@').count() != 1
            || !mailcraft_model::is_valid_email(&address)
        {
            return Err("Enter one full email address, such as name@example.org.");
        }
        if self.0.len() >= 500 {
            return Err("You can exclude up to 500 addresses.");
        }
        if !self.0.insert(address) {
            return Err("Already on the list.");
        }
        Ok(())
    }
    pub fn remove(&mut self, address: &str) {
        self.0.remove(address);
    }
    pub fn contains(&self, address: &str) -> bool {
        !self.is_empty() && self.0.contains(&address.trim().to_lowercase())
    }
    pub fn matches(&self, m: &Message) -> bool {
        !self.is_empty()
            && (self.contains(&m.from.email) || m.reply_to.iter().chain(&m.to).chain(&m.cc).chain(&m.bcc).any(|a| self.contains(&a.email)))
    }
    pub fn matches_list(&self, text: &str) -> bool {
        !self.is_empty() && Address::parse_list(text).iter().any(|a| self.contains(&a.email))
    }
}
impl crate::UiState {
    pub fn scan_excluded(&self, m: &Message) -> bool {
        self.never_scan.matches(m)
    }
}
