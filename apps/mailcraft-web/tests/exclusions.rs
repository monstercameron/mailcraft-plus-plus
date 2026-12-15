// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use mailcraft_model::{Address, Message};
use mailcraft_ui_egui::UiState;
#[test]
fn exclusions_round_trip_and_only_match_exact_addresses() {
    let mut ui = UiState::default();
    ui.never_scan.add(" Private+Docs@Example.org ").unwrap();
    for bad in ["alice", "*@example.org", "bob@example.org,a@example.org", "a@@example.org", "Private+Docs@example.org"] {
        assert!(ui.never_scan.add(bad).is_err());
    }
    let saved = serde_json::to_string(&ui).unwrap();
    let mut loaded: UiState = serde_json::from_str(&saved).unwrap();
    let address = Address::new("Test", "PRIVATE+DOCS@EXAMPLE.ORG");
    let mut msg = Message { from: address.clone(), ..Default::default() };
    assert!(loaded.scan_excluded(&msg));
    msg.from = Address::new("Private+Docs@Example.org", "public@example.org");
    assert!(!loaded.scan_excluded(&msg));
    assert!(!loaded.never_scan.contains("private@example.org"));
    assert!(loaded.never_scan.matches_list("Test <private+docs@example.org>"));
    msg.cc.push(address);
    assert!(loaded.scan_excluded(&msg));
    loaded.never_scan.remove("private+docs@example.org");
    assert!(!loaded.scan_excluded(&msg));
}
