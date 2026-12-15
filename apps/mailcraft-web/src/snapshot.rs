// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Validate a complete Gmail comparison before passing any changes to MailCraft.
//! No storage calls, IMAP writes, or inference from missing page rows.
use mailcraft_model::{
    FolderKind, Id, Mailbox,
    sync::{FolderDelta, RemoteFlags},
};
use serde::Deserialize;
use std::collections::HashSet;

#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
pub struct FlagRow {
    #[serde(rename = "UID")]
    uid: u32,
    flags: Option<Vec<String>>,
}
pub fn remote(uid: u32, flags: Option<&[String]>) -> RemoteFlags {
    let has = |s: &str| flags.unwrap_or_default().iter().any(|f| f.eq_ignore_ascii_case(s));
    RemoteFlags { uid, read: has("\\Seen"), flagged: has("\\Flagged"), answered: has("\\Answered"), draft: has("\\Draft") }
}
pub fn merge(mb: &Mailbox, account: Id, delta: &mut FolderDelta, asked: &[u32], present: Vec<FlagRow>, gone: Vec<u32>) -> bool {
    let Some(folder) = mb.folder_of_kind(account, FolderKind::Inbox).and_then(|id| mb.folder(id)) else { return false };
    if folder.uid_validity != delta.uid_validity || delta.uid_validity == 0 || delta.id != Some(folder.id) {
        return false;
    }
    let mut expected: HashSet<_> = asked.iter().copied().collect();
    if expected.len() != asked.len() || expected.contains(&0) {
        return false;
    }
    let mut flags = Vec::new();
    for row in present {
        if !expected.remove(&row.uid) {
            return false;
        }
        flags.push(remote(row.uid, row.flags.as_deref()));
    }
    for uid in &gone {
        if !expected.remove(uid) {
            return false;
        }
    }
    if !expected.is_empty() {
        return false;
    }
    let safe: HashSet<_> = mb
        .messages_in(folder.id)
        .filter(|m| m.account == account && m.uid != 0 && !m.draft && !m.parts_removed && !m.body_is_kept())
        .map(|m| m.uid)
        .collect();
    delta.flags.extend(flags.into_iter().filter(|f| safe.contains(&f.uid)));
    // Never remove drafts, local filings, or messages with local changes awaiting sync.
    let gone: HashSet<_> = gone.into_iter().collect();
    delta.removed.extend(
        mb.messages_in(folder.id)
            .filter(|m| {
                safe.contains(&m.uid)
                    && gone.contains(&m.uid)
                    && !m.pinned
                    && m.categories.is_empty()
                    && m.synced.is_none_or(|base| base == RemoteFlags::of(m, m.uid))
            })
            .map(|m| m.uid),
    );
    delta.complete = false;
    true
}

#[cfg(test)]
#[path = "snapshot_tests.rs"]
mod tests;
