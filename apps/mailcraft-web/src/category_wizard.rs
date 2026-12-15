// SPDX-License-Identifier: MIT OR Apache-2.0
//! Suggestions use the current in-memory account only. Never fetch a body, open
//! a message, or turn a sender's words into a classifier instruction.
use crate::neural;
use mailcraft_engine::Session;
use mailcraft_model::{Id, Mailbox};
use std::collections::HashSet;

// Every topic groups related tasks, not particular companies. Aliases also cover
// existing user-created category names. A single mail can evidence several gaps.
type Topic = (&'static str, &'static str, &'static str, &'static str);
const TOPICS: &[Topic] = &[
    (
        "Account Security",
        "Sign-in alerts, verification codes, password changes and account recovery",
        "security|verification|authentication|login alerts|sign ins",
        "verification code|password reset|login code|sign in|new login|security alert|new device|one time code|verify your|two factor|unusual activity|password changed|account recovery|access code",
    ),
    (
        "Meetings & Events",
        "Invitations, calendars, reschedules, webinars and event registrations",
        "meetings|events|calendar|invitations",
        "invitation|invited you|agenda|rsvp|webinar|calendar|rescheduled|conference|event registration|meeting|workshop",
    ),
    (
        "Subscriptions & Renewals",
        "Subscription changes, recurring charges, trials and membership renewals",
        "renewals|subscriptions|memberships",
        "renews|auto renewal|renewal|subscription|membership|trial ends|trial expires|recurring payment|plan changes",
    ),
    (
        "Support & Cases",
        "Support tickets, help desk updates and service case resolutions",
        "support|tickets|support cases",
        "support request|support ticket|ticket number|case number|case id|customer support|support case|help desk|ticket has",
    ),
    (
        "Social & Communities",
        "Direct messages, comments, mentions, new followers and community replies",
        "social|communities|social networks",
        "commented|mentioned you|new follower|sent you a message|connection request|replied to|friend request|following you|new message from|community update",
    ),
    (
        "Health & Care",
        "Medical appointments, prescriptions, test results and patient messages",
        "health|medical|healthcare",
        "pharmacy|prescription|patient portal|appointment reminder|lab results|clinic|doctor|dentist|dental|medical",
    ),
    (
        "Courses & Learning",
        "Coursework, training, certification and school announcements",
        "education|learning|courses|school",
        "enrollment|university|course|assignment|training|classroom|certificate|certification|syllabus|lesson|scholarship",
    ),
    (
        "Home & Utilities",
        "Housing, utility bills, home maintenance and service outages",
        "utilities|housing|home services",
        "electricity|water bill|utility bill|electric bill|service outage|rent payment|lease|maintenance request|property management|internet bill",
    ),
    (
        "Policy & Legal",
        "Policy changes, new terms, legal notices and agreements",
        "legal|policies|privacy",
        "privacy policy|privacy notice|terms of service|terms of use|agreement|legal notice|terms and conditions|policy update",
    ),
    (
        "Documents & Signatures",
        "Shared files, requests for review and e-signatures",
        "documents|signatures|shared files",
        "shared a file|shared with you|signature requested|document|please sign|shared a folder|access request|shared a spreadsheet|shared a presentation",
    ),
    (
        "Benefits & Payroll",
        "Pay statements, time off, benefits enrollment and employer notices",
        "payroll|benefits|human resources",
        "paycheck|pay stub|payslip|pay statement|open enrollment|employee benefits|time off|payroll|direct deposit",
    ),
    (
        "Taxes & Filing",
        "Tax forms, filing deadlines, refunds and tax authority notices",
        "tax|taxes",
        "tax return|tax form|tax refund|tax statement|irs|1099|w 2|tax document",
    ),
    (
        "Insurance & Claims",
        "Policy coverage, insurance premiums, claims and renewals",
        "insurance|claims",
        "coverage|insurance|claim number|premium payment|claim status",
    ),
    (
        "Games & Entertainment",
        "Game releases, streaming shows, music and entertainment updates",
        "gaming|entertainment|games",
        "game release|gaming|video game|steam|playstation|xbox|new episode|watch now|now streaming|playlist|concert",
    ),
    (
        "Product Updates",
        "Feature launches, change logs, version upgrades and release notes",
        "product updates|release notes|product news",
        "release notes|new features|what s new|changelog|now available|introducing|product update|feature update|new release",
    ),
    (
        "System Alerts",
        "Service incidents, build failures, outages and infrastructure warnings",
        "system alerts|monitoring|incidents",
        "incident|outage|downtime|build failed|workflow run|deployment failed|service disruption|monitoring alert|usage limit|quota exceeded|billing alert",
    ),
    (
        "Development Reviews",
        "Code changes, pull requests, issue discussions and review requests",
        "code reviews|pull requests|development reviews",
        "pull request|merge request|code review|requested your review|opened an issue|review requested|commit|repository|closed issue",
    ),
    (
        "AI & Research",
        "Model releases, research papers and applied machine learning",
        "artificial intelligence|ai research|machine learning",
        "language model|machine learning|artificial intelligence|research paper|arxiv|generative ai|llm|gpt|openai|claude|deep learning|ai model",
    ),
    (
        "Travel",
        "Flights, accommodation, transit and booking details",
        "travel|trips",
        "flight|boarding pass|hotel|itinerary|trip confirmation|check in for",
    ),
    (
        "Careers",
        "Applications, interviews, recruiting and job alerts",
        "careers|jobs|job search|recruiting",
        "interview|job alert|application received|hiring|recruiter|job opening|your application",
    ),
    ("Receipts", "Invoices and payment confirmations", "receipts|invoices", "receipt|invoice|payment received|payment confirmation"),
    (
        "Orders",
        "Purchases, returns, shipping and delivery",
        "orders|shipping|deliveries",
        "order confirmation|your order|shipped|out for delivery|delivered|tracking number",
    ),
    (
        "Finance",
        "Bank accounts, investments and statements",
        "banking|finance|investments",
        "bank statement|your statement|brokerage|investment|credit card|transaction alert",
    ),
    (
        "Newsletters",
        "Recurring editorial digests and curated news",
        "newsletters|digests|news",
        "newsletter|weekly digest|daily digest|weekly roundup|this week in",
    ),
    ("Promotions", "Special offers, sales and discounts", "promotions|deals|offers", "discount|special offer|sale ends|save on|limited time|coupon"),
    (
        "Technology",
        "Software, cloud platforms and developer services",
        "technology|software|tech",
        "software|cloud platform|developer|api key|developer tools|code editor",
    ),
];
const COLORS: [&str; 6] = ["#2F6FD0", "#1A9BA6", "#7E57C2", "#E07B1F", "#C24E9A", "#2E8B57"];
fn words(s: &str) -> String {
    let mut out = String::from(" ");
    for word in s.split(|c: char| !c.is_alphanumeric()).filter(|w| !w.is_empty()) {
        out.push_str(&word.to_lowercase());
        out.push(' ');
    }
    out
}
fn phrases(s: &str) -> Vec<String> {
    s.split('|').map(words).collect()
}
fn hits(text: &str, terms: &[String]) -> bool {
    terms.iter().any(|term| text.contains(term))
}
struct Suggestion {
    name: String,
    hint: String,
    color: &'static str,
    matches: usize,
    examples: Vec<Id>,
    selected: bool,
}
pub struct Wizard {
    account: Id,
    opening: u64,
    scanned: usize,
    suggestions: Vec<Suggestion>,
    review: bool,
    problem: String,
}
impl Wizard {
    pub fn scan(s: &Session, account: Id, excluded: &mailcraft_ui_egui::ScanExclusions) -> Self {
        let mb = &s.mailbox;
        let saved: Vec<_> = mb.categories_of(account).iter().map(|c| words(&c.name)).collect();
        let mut gaps: Vec<_> = TOPICS
            .iter()
            .enumerate()
            .filter_map(|(i, &(name, hint, aliases, terms))| {
                let aliases = phrases(aliases);
                if saved.iter().any(|existing| *existing == words(name) || hits(existing, &aliases)) {
                    return None;
                }
                Some((
                    Suggestion {
                        name: name.into(),
                        hint: hint.into(),
                        color: COLORS[i % COLORS.len()],
                        matches: 0,
                        examples: Vec::new(),
                        selected: false,
                    },
                    phrases(terms),
                ))
            })
            .collect();
        let mut scanned = 0;
        for m in mb.messages.values().filter(|m| m.account == account && !excluded.matches(m)) {
            scanned += 1;
            let mut subject = words(&m.subject.chars().take(360).collect::<String>());
            let mut text = String::new();
            if !m.parts_sealed && !m.has_original() && !m.looks_protected() {
                if !m.unfetched && !m.body_is_kept() {
                    text = words(&m.shown_text().chars().take(960).collect::<String>());
                } else if let Some(snippet) = &m.list_excerpt {
                    text = words(snippet);
                }
                if let Some(summary) = &m.list_summary {
                    subject.push_str(&words(summary));
                }
            }
            for (idea, terms) in &mut gaps {
                if hits(&subject, terms) || hits(&text, terms) {
                    idea.matches += 1;
                    if idea.examples.len() < 3 {
                        idea.examples.push(m.id);
                    }
                }
            }
        }
        let mut suggestions: Vec<_> = gaps.into_iter().map(|(item, _)| item).filter(|item| item.matches >= 2).collect();
        suggestions.sort_by_key(|item| std::cmp::Reverse(item.matches));
        Self { account, opening: s.openings(), scanned, suggestions, review: false, problem: String::new() }
    }
    fn validate(&self, mb: &Mailbox) -> Result<(), String> {
        let mut seen = HashSet::new();
        for item in self.suggestions.iter().filter(|i| i.selected) {
            let name = item.name.trim();
            if name.is_empty() || name.chars().count() > 48 || name.contains([',', ';', '/', '\\', '\n', '\r']) || item.hint.trim().is_empty() {
                return Err("Enter a short category name and a description for each rule.".into());
            }
            if !seen.insert(words(name)) || mb.category_of(self.account, name).is_some() {
                return Err(format!("Choose another name for {name}. That category already exists."));
            }
            if mb.folders.iter().any(|f| {
                f.account == self.account && f.parent.is_none() && f.name.eq_ignore_ascii_case(name) && !neural::safe_folder(mb, self.account, f.id)
            }) {
                return Err(format!("Choose another folder name for {name}."));
            }
        }
        if seen.is_empty() {
            return Err("Choose a suggestion to continue.".into());
        }
        Ok(())
    }
    fn save(&mut self, s: &mut Session) -> Result<usize, String> {
        if self.opening != s.openings() {
            return Err("The mailbox changed. Scan again.".into());
        }
        self.validate(&s.mailbox)?;
        let mut added = 0;
        for item in self.suggestions.iter_mut().filter(|i| i.selected) {
            neural::add(s, self.account, &item.name, &item.hint, item.color, None)?;
            item.selected = false;
            added += 1;
        }
        Ok(added)
    }
    /// Some(0) returns to Rules without changes.
    pub fn ui(
        &mut self,
        s: &mut Session,
        account: Id,
        ui: &mut egui::Ui,
        ready: bool,
        excluded: &mailcraft_ui_egui::ScanExclusions,
    ) -> Option<usize> {
        if self.opening != s.openings() || account != self.account {
            return Some(0);
        }
        ui.spacing_mut().item_spacing.y = 8.;
        let count = self.suggestions.iter().filter(|i| i.selected).count();
        ui.strong(if self.review { "2 of 2   Review filing rules" } else { "1 of 2   Suggested categories" });
        if self.review {
            ui.label("Edit the category name and tell Jev what belongs there. Each rule uses a matching local folder. Existing messages stay where they are.");
        } else {
            ui.label(format!("Loaded messages scanned  {}     Suggested categories  {}", self.scanned, self.suggestions.len()));
            ui.weak("Based on subjects and text already in memory. No downloads or AI calls. Counts are estimates and can overlap.");
        }
        ui.separator();
        if self.suggestions.is_empty() {
            ui.label("No new topic matched at least two messages. Scan again after loading another page.");
        }
        egui::ScrollArea::vertical().id_salt(("category-suggestions", self.review)).max_height(375.).show(ui, |ui| {
            ui.set_min_width(ui.available_width());
            for (idx, item) in self.suggestions.iter_mut().enumerate() {
                if self.review && !item.selected {
                    continue;
                }
                ui.push_id(idx, |ui| {
                    if self.review {
                        ui.horizontal(|ui| {
                            ui.label("Category");
                            ui.add(egui::TextEdit::singleline(&mut item.name).char_limit(48).desired_width(222.));
                        });
                        ui.add(egui::TextEdit::singleline(&mut item.hint).char_limit(100).desired_width(f32::INFINITY));
                        ui.weak(format!("Move to  ›  {}", item.name.trim()));
                    } else {
                        ui.horizontal(|ui| {
                            ui.checkbox(&mut item.selected, egui::RichText::new(&item.name).strong());
                            ui.weak(format!("{} matches", item.matches));
                        });
                        ui.indent("topic", |ui| {
                            ui.label(&item.hint);
                            ui.collapsing("Examples", |ui| {
                                for id in &item.examples {
                                    if let Some(m) = s.mailbox.message(*id) {
                                        ui.add(egui::Label::new(&m.subject).truncate());
                                    }
                                }
                            });
                        });
                    }
                    ui.separator();
                });
            }
        });
        if !self.problem.is_empty() {
            ui.label(&self.problem);
        }
        let mut done = None;
        ui.horizontal(|ui| {
            if self.review {
                if ui.button("Back").clicked() {
                    self.review = false;
                    self.problem.clear();
                }
                if ui.add_enabled(ready && count > 0, egui::Button::new(format!("Add rules ({count})"))).clicked() {
                    match self.save(s) {
                        Ok(n) => done = Some(n),
                        Err(why) => self.problem = why,
                    }
                }
            } else {
                if ui.add_enabled(count > 0, egui::Button::new(format!("Review ({count})"))).clicked() {
                    self.review = true;
                    self.problem.clear();
                }
                if ui.button("Scan again").clicked() {
                    *self = Self::scan(s, account, excluded);
                }
            }
            if ui.button("Cancel").clicked() {
                done = Some(0)
            }
        });
        done
    }
}
#[cfg(test)]
mod tests {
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
}
