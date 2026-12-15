// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Pure scheduling, navigation safety and warning logic for older Gmail neural filtering.
//! Kept free of browser/WASM dependencies so it is tested directly on the host.
#![cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]

use mailcraft_model::neural_history::{HistoryRange, MAX_PAGE};
use std::collections::HashSet;

/// Combined concurrency cap shared across incoming, manual and historical Jev jobs.
#[cfg_attr(target_arch = "wasm32", allow(dead_code))]
pub const MAX_COMBINED_JOBS: usize = 10;

/// Build a clean `?inbox=<page>` search string while preserving non-inbox flags such as `webgl`.
pub fn page_search(current_query: &str, target_page: usize) -> String {
    let page = target_page.min(MAX_PAGE);
    let mut parts = Vec::new();
    for part in current_query.trim_start_matches('?').split('&') {
        if part.is_empty() {
            continue;
        }
        let key = part.split('=').next().unwrap_or("");
        if key == "inbox" {
            continue;
        }
        parts.push(part.to_owned());
    }
    parts.push(format!("inbox={page}"));
    format!("?{}", parts.join("&"))
}

/// Reason programmatic page navigation must wait or pause.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum NavigationBlocker {
    NotWriter,
    DraftOpen,
    EditingSignature,
    DialogOpen,
    EditorOrWizardOpen,
    ActiveJobs,
    SyncingOrOffline,
    UnsavedChanges,
    PageOutOfRange,
}

impl NavigationBlocker {
    /// Whether this blocker should automatically pause the history run rather than simply waiting.
    pub fn should_auto_pause(self) -> bool {
        matches!(self, Self::NotWriter | Self::DraftOpen | Self::EditingSignature | Self::PageOutOfRange)
    }

    pub fn pause_message(self) -> &'static str {
        match self {
            Self::DraftOpen => "Paused because a draft is open. Save or close your draft, then Resume.",
            Self::EditingSignature => "Paused while editing a signature. Finish editing, then Resume.",
            Self::NotWriter => "Paused because another tab holds mailbox writes.",
            Self::PageOutOfRange => "Paused at the maximum Inbox page limit.",
            _ => "Waiting to save before advancing to the next Inbox page.",
        }
    }
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct NavigationState {
    pub writer: bool,
    pub clean: bool,
    pub settled: bool,
    pub syncing: bool,
    pub offline: bool,
    pub active_jobs: bool,
    pub composing_drafts: usize,
    pub editing_signature: bool,
    pub dialog_open: bool,
    pub filter_subview_open: bool,
    pub target_page: usize,
}

/// Decide whether active draft/signature editing must immediately pause history filtering.
pub fn active_draft_blocker(composing_drafts: usize, editing_signature: bool) -> Option<NavigationBlocker> {
    if composing_drafts > 0 {
        return Some(NavigationBlocker::DraftOpen);
    }
    if editing_signature {
        return Some(NavigationBlocker::EditingSignature);
    }
    None
}

/// Decide whether WASM may safely perform programmatic page navigation right now.
pub fn navigation_blocker(state: NavigationState) -> Option<NavigationBlocker> {
    if !state.writer {
        return Some(NavigationBlocker::NotWriter);
    }
    if let Some(blocker) = active_draft_blocker(state.composing_drafts, state.editing_signature) {
        return Some(blocker);
    }
    if state.target_page > MAX_PAGE {
        return Some(NavigationBlocker::PageOutOfRange);
    }
    if state.dialog_open {
        return Some(NavigationBlocker::DialogOpen);
    }
    if state.filter_subview_open {
        return Some(NavigationBlocker::EditorOrWizardOpen);
    }
    if state.active_jobs {
        return Some(NavigationBlocker::ActiveJobs);
    }
    if state.syncing || state.offline {
        return Some(NavigationBlocker::SyncingOrOffline);
    }
    if !state.clean || !state.settled {
        return Some(NavigationBlocker::UnsavedChanges);
    }
    None
}

/// Ordered dispatch plan enforcing 10 combined max jobs and strict incoming > manual > history priority.
#[cfg_attr(target_arch = "wasm32", allow(dead_code))]
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct DispatchPlan {
    pub incoming: Vec<u32>,
    pub manual: Vec<u32>,
    pub history: Vec<u32>,
}

/// Compute which UIDs to launch in one tick without exceeding `MAX_COMBINED_JOBS` or duplicating UIDs.
#[cfg_attr(target_arch = "wasm32", allow(dead_code))]
pub fn plan_dispatch(
    active_uids: &HashSet<u32>,
    incoming_due: &[u32],
    manual_due: &[u32],
    history_due: &[u32],
    incoming_pending: &HashSet<u32>,
) -> DispatchPlan {
    let mut plan = DispatchPlan::default();
    let mut used = active_uids.clone();
    let mut slots = MAX_COMBINED_JOBS.saturating_sub(used.len());
    let mut incoming_left = 0usize;
    for &uid in incoming_due {
        if uid == 0 || used.contains(&uid) {
            continue;
        }
        if slots == 0 {
            incoming_left += 1;
            continue;
        }
        used.insert(uid);
        plan.incoming.push(uid);
        slots -= 1;
    }
    if incoming_left > 0 {
        return plan;
    }
    for &uid in manual_due {
        if slots == 0 {
            break;
        }
        if uid == 0 || used.contains(&uid) || incoming_pending.contains(&uid) {
            continue;
        }
        used.insert(uid);
        plan.manual.push(uid);
        slots -= 1;
    }
    for &uid in history_due {
        if slots == 0 {
            break;
        }
        if uid == 0 || used.contains(&uid) || incoming_pending.contains(&uid) {
            continue;
        }
        used.insert(uid);
        plan.history.push(uid);
        slots -= 1;
    }
    plan
}

/// Explicit credit warning shown before the user confirms starting an older Gmail filter run.
pub fn credit_warning(eligible: usize, range: HistoryRange, luna_review: bool, connected: bool, missing_bodies: usize) -> String {
    let provider = if luna_review { "TypeSafe Jev (and Luna for borderline junk)" } else { "TypeSafe Jev" };
    let mut msg = format!(
        "This will evaluate up to {eligible} eligible Inbox {} ({}) with {provider}, which uses API credits.",
        if eligible == 1 { "message" } else { "messages" },
        range.label()
    );
    if !connected && missing_bodies > 0 {
        msg.push_str(&format!(
            " Gmail sync is currently paused: {missing_bodies} {} without cached bodies will pause the run until you Sync Inbox.",
            if missing_bodies == 1 { "message" } else { "messages" }
        ));
    }
    msg
}

/// Explicit credit warning shown before the user confirms a full Resync All run
/// covering the complete Gmail Inbox and previously filed local Gmail messages in custom folders and Archive.
pub fn resync_all_warning(inbox_eligible: usize, filed_count: usize, luna_review: bool, connected: bool, missing_bodies: usize) -> String {
    let provider = if luna_review { "TypeSafe Jev (and Luna for borderline junk)" } else { "TypeSafe Jev" };
    let mut msg = format!(
        "Resync All uses API credits with {provider} to check the complete Gmail Inbox ({inbox_eligible} eligible {}) and re-evaluate up to {filed_count} previously filed {} in custom folders and Archive with your latest rules.",
        if inbox_eligible == 1 { "message" } else { "messages" },
        if filed_count == 1 { "message" } else { "messages" },
    );
    if !connected && missing_bodies > 0 {
        msg.push_str(&format!(
            " Gmail sync is currently paused: {missing_bodies} Inbox {} without cached bodies will pause the Inbox run until you Sync Inbox.",
            if missing_bodies == 1 { "message" } else { "messages" }
        ));
    }
    msg
}

/// Count locally filed messages in custom folders and Archive for an account (excluding Junk).
pub fn filed_message_count(mb: &mailcraft_model::Mailbox, account: mailcraft_model::Id) -> usize {
    mb.messages
        .values()
        .filter(|m| {
            m.account == account
                && !m.draft
                && mb.folder(m.folder).is_some_and(|f| {
                    f.account == account && matches!(f.kind, mailcraft_model::FolderKind::Custom | mailcraft_model::FolderKind::Archive)
                })
        })
        .count()
}

/// Detect a relay 409 error indicating Gmail sync is paused and a missing body cannot be downloaded yet.
pub fn is_reconnect_error(reason: &str) -> bool {
    reason.contains("reconnect Gmail")
}
