// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Only new, significant, screened arrivals can start a single public lookup.
use super::*;
use mailcraft_model::IdentityReview;

#[derive(Default)]
pub(super) struct Scanner {
    queue: VecDeque<Candidate>,
    active: Option<Pending>,
    pub(super) note: Option<&'static str>,
}
struct Candidate {
    id: Id,
    uid: u32,
    epoch: u32,
    account: Id,
    opening: u64,
    sender: String,
    mid: String,
    topic: &'static str,
}
#[derive(serde::Deserialize)]
struct Report {
    summary: String,
    sources: Vec<String>,
}
struct Pending {
    candidate: Candidate,
    stop: Arc<AtomicBool>,
    rx: mpsc::Receiver<Result<Option<Report>>>,
}
impl Drop for Pending {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::Relaxed);
    }
}

fn topic(subject: &str) -> Option<&'static str> {
    let s = subject.chars().take(300).collect::<String>().to_ascii_lowercase();
    if ["re:", "fw:", "fwd:", "automatic reply", "out of office", "newsletter", "digest", "receipt", "alert", "notification"]
        .iter()
        .any(|word| s.contains(word))
    {
        return None;
    }
    for (kind, words) in [
        (
            "hiring",
            &["interview", "job offer", "open role", "position at", "recruiting", "career opportunity", "job opportunity", "your application"][..],
        ),
        ("business", &["contract", "partnership", "proposal", "agreement", "business opportunity", "consulting", "collaboration"][..]),
        ("payment", &["invoice", "wire transfer", "payment request", "bank details", "direct deposit", "payment instructions"][..]),
        ("access", &["access request", "request for access", "send documents", "identity verification", "tax form"][..]),
    ] {
        if words.iter().any(|word| s.contains(word)) {
            return Some(kind);
        }
    }
    None
}

impl Candidate {
    fn current(&self, app: &MailApp, account: Id) -> bool {
        let Some(m) = app.session.mailbox.message(self.id) else { return false };
        self.opening == app.session.openings()
            && self.account == account
            && m.account == account
            && app.ui.neural_after.is_some_and(|(a, v, _)| a == account && v == self.epoch)
            && !app.ui.scan_excluded(m)
            && !app.session.mailbox.in_junk(m.folder)
            && !m.is_automatic_reply()
            && m.in_reply_to.is_empty()
            && crate::list_summaries::allowed(m)
            && m.from.email == self.sender
            && m.message_id == self.mid
            && topic(&m.subject) == Some(self.topic)
    }
}
impl Scanner {
    pub(super) fn consider(&mut self, app: &MailApp, job: &Job) {
        if !app.ui.identity_scan || !app.ui.neural_spam || self.queue.len() >= 32 {
            return;
        }
        let Some(m) = app.session.mailbox.message(job.id) else { return };
        let Some(topic) = topic(&m.subject) else { return };
        let c = Candidate {
            id: job.id,
            account: job.account,
            opening: job.opening,
            uid: job.uid,
            epoch: job.epoch,
            mid: job.identity.clone(),
            sender: m.from.email.clone(),
            topic,
        };
        if c.current(app, job.account) {
            self.queue.push_back(c);
        }
    }
    pub(super) fn activity(&self, rows: &mut mailcraft_ui_egui::message_activity::MessageActivity) {
        if let Some(p) = &self.active {
            rows.report(p.candidate.id, "Identity Scanner is checking public sources");
        }
    }
    pub(super) fn drive(&mut self, app: &mut MailApp, account: Id, ctx: &egui::Context) {
        if !app.ui.identity_scan || !app.ui.neural_spam || app.ui.neural_after.is_none() || !crate::web::writer() || app.offline() {
            *self = Self::default();
            return;
        }
        if let Some(p) = self.active.take()
            && p.candidate.current(app, account)
        {
            match p.rx.try_recv() {
                Err(mpsc::TryRecvError::Empty) => {
                    self.active = Some(p);
                    return;
                }
                Ok(Ok(Some(report))) => {
                    let notes = &mut app.session.mailbox.identity_reviews;
                    notes.retain(|n| n.message != p.candidate.id);
                    if notes.len() >= 256 {
                        notes.drain(..notes.len() - 255);
                    }
                    notes.push(IdentityReview {
                        message: p.candidate.id,
                        sender: p.candidate.sender.clone(),
                        summary: report.summary,
                        sources: report.sources,
                    });
                    app.session.mailbox_changed();
                    self.note = None;
                }
                Ok(Ok(None)) => {}
                _ => self.note = Some("Identity Scanner could not verify public sources. Check Luna and web search access."),
            }
        }
        if crate::storage::status() != "Synced" {
            return;
        }
        while let Some(c) = self.queue.pop_front() {
            if !c.current(app, account) {
                continue;
            }
            let Some(a) = app.session.mailbox.account(account) else { return };
            let data = json!({"Email":a.email,"UID":c.uid,"Validity":c.epoch,"Topic":c.topic,"Sender":c.sender});
            let (tx, rx) = mpsc::channel();
            let stop = Arc::new(AtomicBool::new(false));
            self.active = Some(Pending { candidate: c, stop: stop.clone(), rx });
            let wake = ctx.clone();
            wasm_bindgen_futures::spawn_local(async move {
                let reply = match request("/tunnel/identity", Some(data), stop, 16 << 10).await {
                    Ok(raw) if raw.is_empty() => Ok(None),
                    Ok(raw) => serde_json::from_slice::<Report>(&raw).map(Some).map_err(|_| "Invalid report".to_string()),
                    Err(e) => Err(e.to_string()),
                };
                let _ = tx.send(reply);
                wake.request_repaint();
            });
            break;
        }
    }
}
