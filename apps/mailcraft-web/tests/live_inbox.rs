// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

#[path = "../src/live_inbox.rs"]
mod live_inbox;

#[test]
fn no_extension_of_expired_or_absolute_deadlines() {
    assert!(!live_inbox::renewal_due(449_999., 900_000., 28_800_000., 900));
    assert!(live_inbox::renewal_due(450_000., 900_000., 28_800_000., 900));
    assert!(!live_inbox::renewal_due(900_000., 900_000., 28_800_000., 900));
    assert!(!live_inbox::renewal_due(28_790_000., 28_800_000., 28_800_000., 900));
}

#[test]
fn reconnect_after_failed_handshake_missing_heartbeat_or_clock_jump() {
    assert!(live_inbox::stale(11_000., 1_000., false));
    assert!(!live_inbox::stale(61_000., 1_000., true));
    assert!(live_inbox::stale(91_000., 1_000., true));
    assert!(live_inbox::stale(500., 1_000., true));
}
