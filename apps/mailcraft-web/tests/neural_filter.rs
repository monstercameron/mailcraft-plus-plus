// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
#[path = "../src/category_wizard.rs"]
mod category_wizard;
#[path = "../src/neural.rs"]
mod neural;
use mailcraft_engine::Session;
use mailcraft_model::{Action, FolderKind, Mailbox, Message};
use serde_json::json;
#[test]
fn multi_label_move_is_scoped_and_never_deletes() {
    let mut mb = Mailbox::with_local_account("Test", "test@example.org");
    let a = mb.accounts[0].id;
    let inbox = mb.folder_of_kind(a, FolderKind::Inbox).unwrap();
    let id = mb.add_message(Message { account: a, folder: inbox, ..Default::default() }).unwrap();
    let peer = mb.add_message(Message { account: a, folder: inbox, ..Default::default() }).unwrap();
    let mut s = Session::new(mb);
    for (name, hint, color) in neural::STARTERS {
        neural::add(&mut s, a, name, hint, color, None).unwrap();
    }
    let choices = neural::labels(&s.mailbox, a);
    assert_eq!(choices.len(), 8);
    let request = neural::questions(&json!({"text":"flight receipt"}), &choices);
    assert_eq!(request["questions"]["tag0"]["type"], "noul");
    let mut scores = vec![0.1; 8];
    scores[0] = 0.97;
    scores[2] = 0.90;
    neural::apply(&mut s, a, id, &choices, &scores).unwrap();
    let m = s.mailbox.message(id).unwrap();
    assert_eq!(m.folder, choices[0].folder);
    assert!(m.has_category("Travel") && m.has_category("Receipts") && !m.read);
    let totals = neural::totals(&s.mailbox, a, &choices);
    assert_eq!(totals[0], (1, 1));
    assert_eq!(totals[2], (1, 1));
    s.mailbox.message_mut(id).unwrap().read = true;
    assert_eq!(neural::totals(&s.mailbox, a, &choices)[0], (1, 0));
    assert_eq!(s.mailbox.messages.len(), 2);
    assert_eq!(s.mailbox.message(peer).unwrap().folder, inbox);
    s.mailbox.rules[0].actions.push(Action::Delete);
    assert!(neural::apply(&mut s, a, peer, &choices, &scores).is_err());
    assert_eq!(neural::labels(&s.mailbox, a).len(), 7);
    assert_eq!(s.mailbox.message(peer).unwrap().folder, inbox);
}
#[test]
fn untrusted_results_cannot_supply_actions() {
    assert!(neural::scores(br#"{"answers":{"tag0":{"type":"noul","noul":0.98}}}"#, 1).is_ok());
    for b in [json!({"answers":{"tag0":{"type":"noul","noul":2}}}), json!({"answers":{"move":{"folder":"Trash"}}}), json!({"answers":{}})] {
        assert!(neural::scores(b.to_string().as_bytes(), 1).is_err());
    }
}

#[test]
fn recent_batch_is_bounded_and_does_not_read_or_include_drafts() {
    let mut mb = Mailbox::with_local_account("Test", "test@example.org");
    let account = mb.accounts[0].id;
    let folder = mb.folder_of_kind(account, FolderKind::Inbox).unwrap();
    let mut ids = Vec::new();
    for n in 0..26u32 {
        ids.push(mb.add_message(Message { account, folder, uid: 100 - n, received: n.into(), draft: n == 25, ..Default::default() }).unwrap());
    }
    let batch = neural::recent(&mb, account, &std::collections::HashSet::from([ids[24]]));
    assert_eq!(batch, ids[4..24].iter().copied().rev().collect::<Vec<_>>());
    assert!(mb.messages_in(folder).all(|m| !m.read));
}

#[test]
fn category_guidance_survives_reload_and_rejects_stale_scores() {
    let mut mb = Mailbox::with_local_account("Test", "inbox@example.org");
    let account = mb.accounts[0].id;
    let folder = mb.folder_of_kind(account, FolderKind::Inbox).unwrap();
    let id = mb.add_message(Message { account, folder, ..Default::default() }).unwrap();
    let mut s = Session::new(mb);
    neural::add(&mut s, account, "Travel", "Trips", "#2F6FD0", None).unwrap();
    let original = neural::labels(&s.mailbox, account);
    let old = original[0].clone();
    neural::refine(&mut s, account, &old, "Confirmed trips", "Airline tickets", "Deal alerts").unwrap();
    assert!(neural::apply(&mut s, account, id, &original, &[0.99]).is_err());
    assert!(neural::refine(&mut s, account, &old, "Stale", "", "").is_err());
    let bytes = serde_json::to_vec(&s.mailbox).unwrap();
    let mut restored = Session::new(serde_json::from_slice(&bytes).unwrap());
    let labels = neural::labels(&restored.mailbox, account);
    assert_eq!(labels.len(), 1);
    let q = neural::questions(&json!({"subject":"Trip"}), &labels);
    let question = &q["questions"]["tag0"];
    assert_eq!(question["criteria"]["true"], "Airline tickets");
    assert_eq!(question["criteria"]["false"], "Deal alerts");
    assert!(question["instructions"].as_str().unwrap().contains("Confirmed trips"));
    assert_eq!(labels[0].folder, old.folder);
    assert_eq!(labels[0].rule, old.rule);
    assert_eq!(restored.mailbox.message(id).unwrap().folder, folder);
    neural::refine(&mut restored, account, &labels[0], "", "", "").unwrap();
    assert!(restored.mailbox.neural_guidance.is_empty());
    assert!(neural::labels(&restored.mailbox, account) == original);
}

#[test]
fn category_rechecks_preserve_manual_tags_and_move_only_managed_mail() {
    let mut mb = Mailbox::with_local_account("Test", "test@example.org");
    let account = mb.accounts[0].id;
    let inbox = mb.folder_of_kind(account, FolderKind::Inbox).unwrap();
    let mut s = Session::new(mb);
    neural::add(&mut s, account, "Travel", "Trips", "#2F6FD0", None).unwrap();
    neural::add(&mut s, account, "Receipts", "Payments", "#2F6FD0", None).unwrap();
    let choices = neural::labels(&s.mailbox, account);
    let id = s
        .mailbox
        .add_message(Message {
            account,
            folder: choices[0].folder,
            read: true,
            categories: vec!["Travel".into(), "Personal".into()],
            ..Default::default()
        })
        .unwrap();
    let old = vec!["Travel".into()];
    let before = s.mailbox.message(id).unwrap().clone();
    assert!(neural::refile(&mut s, account, id, &choices, &[0.1], &old, true).is_err());
    assert!(neural::refile(&mut s, account, id, &choices, &[0.1, f64::NAN], &old, true).is_err());
    assert_eq!(s.mailbox.message(id), Some(&before));
    neural::refile(&mut s, account, id, &choices, &[0.1, 0.98], &old, true).unwrap();
    let m = s.mailbox.message(id).unwrap();
    assert!(m.read && !m.has_category("Travel") && m.has_category("Personal") && m.has_category("Receipts"));
    assert_eq!(m.folder, choices[1].folder);
    neural::refile(&mut s, account, id, &choices, &[0.1, 0.98], &old, true).unwrap();
    assert_eq!(s.mailbox.message(id).unwrap().categories.len(), 2);
    neural::refile(&mut s, account, id, &choices, &[0.1, 0.1], &["Receipts".into()], false).unwrap();
    assert_eq!(s.mailbox.message(id).unwrap().folder, choices[1].folder);
    neural::refile(&mut s, account, id, &choices, &[0.1, 0.1], &["Receipts".into()], true).unwrap();
    assert_eq!(s.mailbox.message(id).unwrap().folder, inbox);
    assert_eq!(s.mailbox.messages.len(), 1);
}

#[test]
fn renamed_category_retains_its_filing_guidance() {
    let mb = Mailbox::with_local_account("Test", "test@example.org");
    let account = mb.accounts[0].id;
    let mut s = Session::new(mb);
    neural::add(&mut s, account, "Travel", "Trips", "#2F6FD0", None).unwrap();
    let old = neural::labels(&s.mailbox, account);
    neural::refine(&mut s, account, &old[0], "Paid travel", "Airfare", "Ads").unwrap();
    s.mailbox.rename_category(account, "Travel", "Trips").unwrap();
    let current = neural::labels(&s.mailbox, account);
    assert_eq!(current[0].name, "Trips");
    assert_eq!(current[0].hint, "Paid travel");
    assert_eq!(current[0].include, "Airfare");
}

#[test]
fn learned_filing_is_scoped_reversible_and_conflict_safe() {
    let mb = Mailbox::with_local_account("Test", "test@example.org");
    let a = mb.accounts[0].id;
    let inbox = mb.folder_of_kind(a, FolderKind::Inbox).unwrap();
    let mut s = Session::new(mb);
    neural::add(&mut s, a, "Travel", "Flights", "#2F6FD0", None).unwrap();
    let labels = neural::labels(&s.mailbox, a);
    let mut m =
        Message { account: a, folder: inbox, uid: 7, subject: "Flight details".into(), categories: vec!["Other".into()], ..Default::default() };
    m.from.email = "Team@example.org".into();
    let mut patterns:Vec<neural::Pattern>=serde_json::from_value(json!([{"ID":"a","Scope":"similar","Sender":"team@example.org","Phrase":"flight","After":7,"Links":null,"Target":{"Name":"Travel","Rule":labels[0].rule,"Folder":labels[0].folder,"Keep":false}}])).unwrap();
    assert_eq!(patterns[0].id, "a");
    assert!(patterns[0].description().contains("flight"));
    assert!(neural::learned(&m, &patterns).is_none());
    m.uid = 8;
    let route = neural::learned(&m, &patterns).unwrap();
    assert_eq!(route.title(), "Travel");
    assert_eq!(route.scores(&labels), vec![1.]);
    patterns.push(neural::Pattern {
        id: "b".into(),
        scope: "thread".into(),
        sender: String::new(),
        links: Some(vec!["<root@test.org>".into()]),
        phrase: String::new(),
        after: 6,
        target: neural::Destination { keep: true, ..Default::default() },
    });
    m.in_reply_to = "root@test.org".into();
    assert!(neural::learned(&m, &patterns).unwrap().keep);
    m.in_reply_to.clear();
    m.from.email = "other@example.org".into();
    assert!(neural::learned(&m, &patterns).is_none());
    let id = s.mailbox.add_message(m).unwrap();
    neural::correct(&mut s, a, id, &route, false, false).unwrap();
    assert_eq!(s.mailbox.message(id).unwrap().folder, labels[0].folder);
    neural::correct(&mut s, a, id, &route, true, false).unwrap();
    let m = s.mailbox.message(id).unwrap();
    assert!(!m.read && m.categories == ["Other"] && m.folder == inbox);
    s.mailbox.rules[0].actions.push(Action::Delete);
    assert!(neural::correct(&mut s, a, id, &route, false, false).is_err());
}
