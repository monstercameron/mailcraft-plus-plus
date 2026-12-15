// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

use crate::gmail_trash::*;
use mailcraft_engine::Session;
use mailcraft_model::{AccountKind, Address, FlagStatus, FolderKind, Id, Mailbox, Message, Pending, Security, Server, sync::RemoteFlags};

fn gmail_session() -> (Session, Id, Id, Id, Id, Id) {
    let mut mb = Mailbox::with_local_account("Owner", "owner@example.org");
    let account = mb.accounts[0].id;
    mb.accounts[0].kind = AccountKind::Imap;
    mb.accounts[0].incoming = Some(Server { host: "imap.gmail.com".into(), port: 993, security: Security::Tls });
    mb.accounts[0].outgoing = Some(Server { host: "smtp.gmail.com".into(), port: 465, security: Security::Tls });

    let inbox = mb.folder_of_kind(account, FolderKind::Inbox).unwrap();
    let deleted = mb.folder_of_kind(account, FolderKind::Deleted).unwrap();
    let f = mb.folder_mut(inbox).unwrap();
    f.remote = "INBOX".into();
    f.uid_validity = 77;
    f.uid_seen = 303;

    let mut m1 = Message {
        account,
        folder: inbox,
        uid: 101,
        from: Address { name: "Alice".into(), email: "alice@example.org".into() },
        subject: "Keep One".into(),
        message_id: "<keep1@example.org>".into(),
        read: true,
        ..Default::default()
    };
    m1.synced = Some(RemoteFlags::of(&m1, 101));
    let id1 = mb.add_message(m1).unwrap();

    let mut m2 = Message {
        account,
        folder: inbox,
        uid: 202,
        from: Address { name: "Bob".into(), email: "bob@example.org".into() },
        subject: "Trash Target".into(),
        message_id: "<target@example.org>".into(),
        flag: FlagStatus::Flagged,
        ..Default::default()
    };
    m2.synced = Some(RemoteFlags::of(&m2, 202));
    let id2 = mb.add_message(m2).unwrap();

    let mut s = Session::new(mb);
    s.sel.messages = vec![id2];
    (s, account, inbox, deleted, id1, id2)
}

#[test]
fn resolves_selected_gmail_inbox_and_local_moved_messages() {
    let (mut s, _account, _inbox, deleted, _id1, id2) = gmail_session();

    let target = resolve_message(&s, id2).unwrap();
    assert_eq!(target.email, "owner@example.org");
    assert_eq!(target.uid_validity, 77);
    assert_eq!(target.uid, 202);
    assert!(!target.in_deleted);
    assert_eq!(request_body(&target), serde_json::json!({"Email": "owner@example.org", "Validity": 77, "UID": 202}));

    // A message moved locally (e.g. by Jev or local Delete) keeps its original INBOX UID in Pending::Move.
    s.mailbox.move_message(id2, deleted).unwrap();
    let moved_target = resolve_message(&s, id2).unwrap();
    assert_eq!(moved_target.uid, 202);
    assert_eq!(moved_target.uid_validity, 77);
    assert!(moved_target.in_deleted);
}

#[test]
fn rejects_drafts_non_gmail_and_missing_epoch() {
    let (mut s, account, inbox, _deleted, _id1, id2) = gmail_session();

    // Draft is refused.
    s.sel.messages = vec![id2];
    s.mailbox.message_mut(id2).unwrap().draft = true;
    assert!(resolve_message(&s, id2).is_err());
    s.mailbox.message_mut(id2).unwrap().draft = false;

    // Missing UIDVALIDITY epoch is refused.
    s.mailbox.folder_mut(inbox).unwrap().uid_validity = 0;
    assert!(resolve_message(&s, id2).is_err());
    s.mailbox.folder_mut(inbox).unwrap().uid_validity = 77;

    // Non-Gmail host is refused.
    s.mailbox.accounts[0].incoming = Some(Server { host: "imap.example.org".into(), port: 993, security: Security::Tls });
    assert!(resolve_message(&s, id2).is_err());
    s.mailbox.accounts[0].incoming = Some(Server { host: "imap.gmail.com".into(), port: 993, security: Security::Tls });

    // Message with zero UID and no Pending::Move is refused.
    let local_only = s.mailbox.add_message(Message { account, folder: inbox, uid: 0, subject: "Local".into(), ..Default::default() }).unwrap();
    s.sel.messages = vec![local_only];
    assert!(resolve_message(&s, local_only).is_err());
}

#[test]
fn apply_success_moves_only_target_and_preserves_unrelated_mail_flags_and_jev_state() {
    let (mut s, account, inbox, deleted, id1, id2) = gmail_session();
    #[cfg(target_arch = "wasm32")]
    {
        use mailcraft_model::neural_queue::Queue;
        let mut queue = Queue::new((account, 77, 100));
        queue.observe(101, true);
        queue.observe(202, true);
        s.mailbox.neural_queue = Some(queue);
    }
    // Keep an unrelated Pending::Move for message id1.
    let archive = s.mailbox.folder_of_kind(account, FolderKind::Archive).unwrap();
    s.mailbox.pending.push(Pending::Move { account, message: id1, from: "INBOX".into(), uid: 101, synced: None, to: archive });

    let target = resolve_message(&s, id2).unwrap();
    assert!(target_still_matches(&s, &target));
    assert!(stage(&mut s, &target));
    assert!(apply_success(&mut s, &target));

    // Target moved to local Deleted Items (not permanently removed), unlinked from Gmail INBOX, flags preserved.
    let trashed = s.mailbox.message(id2).unwrap();
    assert_eq!(trashed.folder, deleted);
    assert_eq!(trashed.uid, 0);
    assert!(trashed.synced.is_none());
    assert_eq!(trashed.flag, FlagStatus::Flagged);
    assert!(!trashed.read);

    // Unrelated message id1 and its flags/folder/pending op are untouched.
    let kept = s.mailbox.message(id1).unwrap();
    assert_eq!(kept.folder, inbox);
    assert_eq!(kept.uid, 101);
    assert!(kept.read);
    assert_eq!(s.mailbox.pending.len(), 1);
    assert!(matches!(&s.mailbox.pending[0], Pending::Move { message, uid, .. } if *message == id1 && *uid == 101));

    #[cfg(target_arch = "wasm32")]
    {
        use mailcraft_model::neural_queue::Queue;
        // Only trashed UID 202 finished in neural_queue; UID 101 remains queued.
        let q = s.mailbox.neural_queue.as_ref().unwrap();
        assert!(!q.pending.contains_key(&202));
        assert!(q.pending.contains_key(&101));
    }
    // Re-running resolve_message on the now-unlinked message fails cleanly (cannot double-trash).
    s.sel.messages = vec![id2];
    assert!(resolve_message(&s, id2).is_err());
}

#[test]
fn target_mismatch_blocks_apply_and_reply_and_status_errors_are_handled() {
    let (mut s, _account, inbox, _deleted, _id1, id2) = gmail_session();
    let target = resolve_message(&s, id2).unwrap();

    // Epoch change invalidates target and prevents local mutation.
    s.mailbox.folder_mut(inbox).unwrap().uid_validity = 78;
    assert!(!target_still_matches(&s, &target));
    assert!(!apply_success(&mut s, &target));
    assert_eq!(s.mailbox.message(id2).unwrap().folder, inbox);

    // Reply validation rejects mismatched UID, mismatched epoch, or malformed JSON.
    let ok = parse_reply(br#"{"Validity":77,"UID":202,"Revision":"abc","Total":2,"Refreshed":true}"#, &target).unwrap();
    assert!(ok.refreshed);
    assert_eq!(ok.total, 2);
    assert!(parse_reply(br#"{"Validity":78,"UID":202}"#, &target).is_err());
    assert!(parse_reply(br#"{"Validity":77,"UID":999}"#, &target).is_err());
    assert!(parse_reply(b"", &target).is_err());
    assert!(parse_reply(b"not-json", &target).is_err());

    // Status error messages are distinct and non-empty.
    for code in [400, 401, 403, 404, 405, 409, 429, 502, 503, 500] {
        assert!(!error_for_status(code).is_empty(), "empty message for {code}");
    }
    assert_ne!(error_for_status(409), error_for_status(502));
    assert_ne!(error_for_status(404), error_for_status(409));
}

#[test]
fn quick_delete_targets_the_clicked_row_and_rolls_back_with_original_flags() {
    let (mut s, _, inbox, bin, id, other) = gmail_session();
    assert_eq!(s.sel.messages, vec![other]);
    let target = plan(&s, &[id]).unwrap().remove(0);
    assert_eq!(target.uid, 101);
    assert!(stage(&mut s, &target));
    assert_eq!(s.mailbox.message(id).unwrap().folder, bin);
    assert_eq!(s.sel.messages, vec![other]);
    assert_eq!(s.mailbox.message(other).unwrap().folder, inbox);
    assert!(restore(&mut s, &target));
    let msg = s.mailbox.message(id).unwrap();
    assert_eq!((msg.folder, msg.uid, msg.read), (inbox, 101, true));
    assert!(s.mailbox.pending.is_empty());
}

#[test]
fn filed_mail_can_be_deleted_and_failed_moves_return_to_the_filed_folder() {
    let (mut s, account, _, bin, _, id) = gmail_session();
    let archive = s.mailbox.folder_of_kind(account, FolderKind::Archive).unwrap();
    s.mailbox.move_message(id, archive).unwrap();
    let target = plan(&s, &[id]).unwrap().remove(0);
    assert_eq!(target.uid, 202);
    assert!(stage(&mut s, &target));
    assert!(restore(&mut s, &target));
    assert_eq!(s.mailbox.message(id).unwrap().folder, archive);
    assert!(target_still_matches(&s, &target));
    assert!(stage(&mut s, &target));
    assert!(apply_success(&mut s, &target));
    assert_eq!(s.mailbox.message(id).unwrap().folder, bin);
    assert!(s.mailbox.pending.is_empty());
    assert!(plan(&s, &[id]).unwrap().is_empty());
    assert!(!restore(&mut s, &target));
}

#[test]
fn batch_is_pinned_rejects_ambiguous_targets_and_does_not_follow_reused_ids() {
    let (mut s, account, inbox, _, id, other) = gmail_session();
    let targets = plan(&s, &[id, other]).unwrap();
    assert_eq!(targets.iter().map(|t| t.uid).collect::<Vec<_>>(), vec![101, 202]);
    assert!(plan(&s, &[id, id]).is_err());
    let draft = s.mailbox.add_message(Message { account, folder: inbox, draft: true, ..Default::default() }).unwrap();
    assert!(plan(&s, &[draft]).unwrap().is_empty());
    assert!(plan(&s, &[id, draft]).is_err());
    s.mailbox.folder_mut(inbox).unwrap().uid_validity = 78;
    assert!(!stage(&mut s, &targets[0]));
    assert_eq!(s.mailbox.message(id).unwrap().folder, inbox);
    s.mailbox.folder_mut(inbox).unwrap().uid_validity = 0;
    assert!(plan(&s, &[other]).is_err());
}

#[test]
fn confirmation_does_not_override_a_later_manual_move() {
    let (mut s, account, _, _, _, id) = gmail_session();
    let target = plan(&s, &[id]).unwrap().remove(0);
    assert!(stage(&mut s, &target));
    let archive = s.mailbox.folder_of_kind(account, FolderKind::Archive).unwrap();
    s.mailbox.move_message(id, archive).unwrap();
    assert!(!restore(&mut s, &target));
    assert!(apply_success(&mut s, &target));
    assert_eq!(s.mailbox.message(id).unwrap().folder, archive);
    assert!(s.mailbox.pending.is_empty());
}

#[test]
fn relay_all_mail_resolves_pending_moves_without_reordering_or_copying() {
    use mailcraft_engine::list::{ListWindows, RelayLists};
    let (mut s, account, inbox, deleted, first, second) = gmail_session();
    let archive = s.mailbox.folder_of_kind(account, FolderKind::Archive).unwrap();
    s.mailbox.move_message(second, archive).unwrap();
    s.view.folder = inbox;
    let window = ListWindows { all: vec![202, 101], inbox: vec![101], unread: vec![], all_total: 2, inbox_total: 1, unread_total: 0 };
    assert!(RelayLists::resolve(&s, deleted, 0, &window).is_none());
    s.set_relay_lists(RelayLists::resolve(&s, inbox, 0, &window).unwrap());
    s.view.all_mail = true;
    let rows = s.rows();
    assert_eq!(rows.iter().map(|r| r.id).collect::<Vec<_>>(), vec![second, first]);
    assert!(rows.iter().all(|r| r.members == [r.id] && r.group.is_none()));
    s.view.all_mail = false;
    let rows = s.rows();
    assert_eq!(rows.iter().map(|r| r.id).collect::<Vec<_>>(), vec![first]);
    assert_eq!(s.mailbox.message(second).unwrap().folder, archive);
}
