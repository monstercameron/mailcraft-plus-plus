// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use super::*;
use serde_json::json;

#[test]
fn learned_importance_survives_reopen_without_touching_mail_or_gmail_flags() {
    let now = 1791993600;
    let mut s = Session::at(crate::sample::mailbox(now, 0), now, 0);
    s.view.folder = s.mailbox.inbox().unwrap();
    s.view.conversations = false;
    let before = rows(&s);
    let id = before.last().unwrap().id;
    let original = s.mailbox.message(id).unwrap().clone();
    let rev = s.rev();
    s.run("mail.important", &json!({"ids":[id]})).unwrap();
    assert!(s.rev() > rev);
    assert_eq!(rows(&s).first().unwrap().id, id);
    let saved = serde_json::to_value(&s.mailbox).unwrap();
    assert_eq!(saved["learnedImportance"]["marks"][id.to_string()]["manual"], true);
    s.mailbox = serde_json::from_value(saved).unwrap();
    s.run("view.filter", &json!({"value":"important"})).unwrap();
    assert_eq!(rows(&s).len(), 1);
    s.run("mail.important", &json!({"ids":[id],"value":false})).unwrap();
    assert!(rows(&s).is_empty());
    s.run("view.filter", &json!({"value":"all"})).unwrap();
    assert_eq!(rows(&s), before);
    assert_eq!(s.mailbox.message(id), Some(&original));
}

#[test]
fn learned_importance_finds_filed_mail_and_skips_junk() {
    let now = 1791993600;
    let mut s = Session::at(crate::sample::mailbox(now, 0), now, 0);
    s.view.folder = s.mailbox.inbox().unwrap();
    let row = rows(&s).last().unwrap().clone();
    let id = *row.members.last().unwrap();
    s.run("mail.important", &json!({"ids":[id]})).unwrap();
    assert!(rows(&s).first().unwrap().members.contains(&id));
    s.run("view.filter", &json!({"value":"important"})).unwrap();
    let account = s.mailbox.message(id).unwrap().account;
    for (kind, n) in [(FolderKind::Archive, 1), (FolderKind::Junk, 0), (FolderKind::Deleted, 0)] {
        let folder = s.mailbox.folder_of_kind(account, kind).unwrap();
        s.mailbox.message_mut(id).unwrap().folder = folder;
        s.mailbox_changed();
        assert_eq!(rows(&s).len(), n);
    }
}
