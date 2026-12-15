// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use super::*;
use mailcraft_engine::{Session, cmd::account::apply_sync};
use mailcraft_model::{AccountKind, Message};
fn fixture() -> (Mailbox, Id, FolderDelta) {
    let mut mb = Mailbox::with_local_account("Synthetic", "sample@example.org");
    mb.accounts[0].kind = AccountKind::Imap;
    let account = mb.accounts[0].id;
    let folder = mb.folder_of_kind(account, FolderKind::Inbox).unwrap();
    let f = mb.folder_mut(folder).unwrap();
    f.uid_validity = 7;
    f.remote = "INBOX".into();
    f.uid_seen = 8;
    for uid in 1..=8 {
        let mut m = Message { account, folder, uid, subject: format!("item {uid}"), draft: uid == 5, ..Default::default() };
        m.synced = Some(RemoteFlags::of(&m, uid));
        if uid == 3 || uid == 6 {
            m.read = true;
        }
        mb.add_message(m).unwrap();
    }
    (mb, account, FolderDelta { id: Some(folder), kind: FolderKind::Inbox, remote: "INBOX".into(), uid_validity: 7, ..Default::default() })
}
#[test]
fn explicit_absence_only_and_native_flag_merge() {
    let (mb, account, mut delta) = fixture();
    let flags: Vec<FlagRow> = serde_json::from_str(r#"[{"UID":1,"Flags":["\\Seen","\\Flagged"]},{"UID":3,"Flags":[]}]"#).unwrap();
    assert!(merge(&mb, account, &mut delta, &[1, 2, 3, 5, 6], flags, vec![2, 5, 6]));
    assert_eq!(delta.removed, vec![2]);
    let mut s = Session::new(mb);
    apply_sync(&mut s, mailcraft_model::sync::SyncResult { account, email: "sample@example.org".into(), folders: vec![delta], ..Default::default() })
        .unwrap();
    let at = |uid| s.mailbox.messages.values().find(|m| m.uid == uid);
    assert!(at(1).unwrap().read && at(3).unwrap().read);
    assert!(at(2).is_none() && at(5).unwrap().draft && at(6).is_some() && at(8).is_some());
}
#[test]
fn incomplete_or_different_epoch_is_not_authoritative() {
    let (mb, a, mut d) = fixture();
    assert!(!merge(&mb, a, &mut d, &[1, 2], vec![], vec![1]));
    assert!(!merge(&mb, a, &mut d, &[1, 2], vec![], vec![1, 1]));
    d.uid_validity = 8;
    assert!(!merge(&mb, a, &mut d, &[1], vec![], vec![1]));
    assert!(d.removed.is_empty());
}
