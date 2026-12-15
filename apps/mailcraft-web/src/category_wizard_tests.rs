// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use super::*;
use mailcraft_model::{FolderKind, Message};
#[test]
fn suggestions_are_read_only_until_review_and_use_native_rules() {
    let mut mb = Mailbox::with_local_account("Test", "test@example.org");
    let a = mb.accounts[0].id;
    let f = mb.folder_of_kind(a, FolderKind::Inbox).unwrap();
    for subject in ["Password reset", "New sign-in", "Job alert", "Job alert", "Your invoice"] {
        mb.add_message(Message {
            account: a,
            folder: f,
            from: mailcraft_model::Address::new("", "private@example.org"),
            subject: subject.into(),
            unfetched: true,
            ..Default::default()
        })
        .unwrap();
    }
    let mut s = Session::new(mb);
    neural::add(&mut s, a, "Careers", "Job applications", "#1A9BA6", None).unwrap();
    let rev = s.rev();
    let mut excluded = mailcraft_ui_egui::ScanExclusions::default();
    excluded.add("private@example.org").unwrap();
    assert_eq!(Wizard::scan(&s, a, &excluded).scanned, 0);
    let mut w = Wizard::scan(&s, a, &Default::default());
    assert_eq!(s.rev(), rev);
    assert_eq!(w.scanned, 5);
    assert_eq!(w.suggestions.len(), 1);
    assert_eq!(w.suggestions[0].name, "Account Security");
    w.suggestions[0].selected = true;
    w.suggestions[0].name = "Careers".into();
    assert!(w.save(&mut s).is_err());
    w.suggestions[0].name = "Login alerts".into();
    assert_eq!(w.save(&mut s).unwrap(), 1);
    assert_eq!(neural::labels(&s.mailbox, a).len(), 2);
    assert!(Wizard::scan(&s, a, &Default::default()).suggestions.is_empty());
    assert!(s.mailbox.messages_in(f).all(|m| !m.read && m.unfetched));
}
