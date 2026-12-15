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
