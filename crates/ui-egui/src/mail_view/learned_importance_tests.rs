// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use crate::people_view::testing;
use serde_json::json;
#[test]
fn learned_importance_tab_and_star_change_only_personal_priority() {
    let mut w = testing::window("view.mail");
    w.state_mut().execute("ui.dismissReminder", json!({"all":true})).unwrap();
    w.state_mut().execute("folder.select", json!({"kind":"inbox"})).unwrap();
    w.state_mut().execute("view.conversations", json!({"value":false})).unwrap();
    w.run_steps(3);
    let id = w.state_mut().session.rows().last().unwrap().id;
    let original = w.state().session.mailbox.message(id).unwrap().clone();
    w.state_mut().execute("mail.important", json!({"ids":[id]})).unwrap();
    w.run_steps(3);
    let tab = w.state().hit.rect("listTab", 3).unwrap();
    testing::click(&mut w, tab.center(), egui::PointerButton::Primary, 1);
    w.run_steps(3);
    assert_eq!(w.state_mut().session.rows().len(), 1);
    let star = w.state().hit.rect("messageImportant", id).unwrap();
    testing::click(&mut w, star.center(), egui::PointerButton::Primary, 1);
    w.run_steps(3);
    assert!(w.state_mut().session.rows().is_empty());
    assert_eq!(w.state().session.mailbox.message(id), Some(&original));
}
