// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use mailcraft_ui_egui::MailApp;
use mailcraft_ui_egui::reading::translation::{
    Detection, Language, MAX_BODY_UNITS, MAX_SUBJECT_CHARS, TargetKey, TranslatedMessage, TranslationRequest, TranslationStatus, content_digest,
    extract_source, status_for,
};

use crate::translation::*;

fn sample_request(subject: &str, body: &str, detected: Detection) -> TranslationRequest {
    TranslationRequest {
        key: TargetKey { opening: 1, account: 1, message: 10, digest: content_digest(subject, body) },
        subject: subject.to_owned(),
        body: body.to_owned(),
        detected,
        truncated: false,
    }
}

#[test]
fn build_payload_uses_translate_purpose_and_blocks_codes_and_oversized_inputs() {
    let req = sample_request("Reunión mañana", "Hola equipo, revisen el informe antes de mañana.", Detection::Foreign(Language::Spanish));
    let payload = build_payload(&req).unwrap();
    assert_eq!(payload["purpose"], PURPOSE);
    assert_eq!(payload["stream"], false);
    let msgs = payload["messages"].as_array().unwrap();
    assert_eq!(msgs.len(), 2);
    assert_eq!(msgs[0]["role"], "system");
    assert_eq!(msgs[1]["role"], "user");
    assert!(msgs[0]["content"].as_str().unwrap().contains("untrusted data"));
    assert!(msgs[0]["content"].as_str().unwrap().contains("Spanish"));
    assert!(msgs[1]["content"].as_str().unwrap().contains("Reunión mañana"));

    // Verification codes and keys must never leave the browser.
    let otp_req = sample_request("Código", "Tu verification code es 482910.", Detection::Foreign(Language::Spanish));
    assert_eq!(build_payload(&otp_req), Err(CODE_BLOCKED));

    let key_req = sample_request("Clave", "Product key: ABCD-EFGH-IJKL", Detection::Foreign(Language::Spanish));
    assert_eq!(build_payload(&key_req), Err(CODE_BLOCKED));

    // Empty and oversized inputs fail closed.
    let empty_req = sample_request("   ", "\n ", Detection::Unknown);
    assert!(build_payload(&empty_req).is_err());

    let oversized_subj = sample_request(&"a".repeat(MAX_SUBJECT_CHARS + 1), "Hola mundo", Detection::Foreign(Language::Spanish));
    assert!(build_payload(&oversized_subj).is_err());

    let oversized_cjk = sample_request("件名", &"あ".repeat(MAX_BODY_UNITS / 3 + 1), Detection::Foreign(Language::Japanese));
    assert!(build_payload(&oversized_cjk).is_err());
}

#[test]
fn translation_masks_contact_and_link_values_before_serialization() {
    let req = sample_request(
        "Contact: private@example.org",
        "Bonjour, consultez https://example.org/invoice?t=private aujourd'hui.",
        Detection::Foreign(Language::French),
    );
    let payload = build_payload(&req).unwrap();
    let input = payload["messages"][1]["content"].as_str().unwrap();
    assert!(input.contains("Bonjour") && input.contains("aujourd'hui"));
    assert!(!input.contains("private") && !input.contains("example.org"));
    assert!(req.subject.contains("private") && req.body.contains("https://"));
    assert_eq!(parse_translation_response(r#"{"body":"hello\u202Ethere"}"#, &req), Err(INVALID));
    assert_eq!(parse_translation_response(r#"{"body":"hello","subject":"test\u001B"}"#, &req), Err(INVALID));
}

#[test]
fn parses_json_fenced_json_and_plain_text_responses_safely() {
    let req = sample_request("Bonjour", "Merci beaucoup pour votre message.", Detection::Foreign(Language::French));

    let json_reply = r#"{"language":"French","subject":"Hello","body":"Thank you very much for your message."}"#;
    let parsed = parse_translation_response(json_reply, &req).unwrap();
    assert_eq!(parsed.subject.as_deref(), Some("Hello"));
    assert_eq!(parsed.body, "Thank you very much for your message.");
    assert_eq!(parsed.source_language.as_deref(), Some("French"));
    assert!(!parsed.truncated);

    // Markdown-fenced JSON is tolerated safely.
    let fenced = "```json\n{\"language\":\"French\",\"subject\":\"Hello\",\"body\":\"Thank you.\"}\n```";
    let parsed_fenced = parse_translation_response(fenced, &req).unwrap();
    assert_eq!(parsed_fenced.body, "Thank you.");
    assert_eq!(parsed_fenced.subject.as_deref(), Some("Hello"));

    // Plain-text fallback preserves local language detection and clears subject.
    let plain = parse_translation_response("Thank you very much for your message.", &req).unwrap();
    assert_eq!(plain.subject, None);
    assert_eq!(plain.body, "Thank you very much for your message.");
    assert_eq!(plain.source_language.as_deref(), Some("French"));

    // Rejects NUL bytes, object replacement chars, and empty bodies.
    assert_eq!(parse_translation_response("{\"body\":\"bad\0text\"}", &req), Err(INVALID));
    assert_eq!(parse_translation_response("{\"body\":\"bad\u{fffc}text\"}", &req), Err(INVALID));
    assert_eq!(parse_translation_response("{\"body\":\"   \"}", &req), Err(INVALID));
}

#[test]
fn parses_relay_envelope_and_maps_http_errors() {
    let ok = br#"{"choices":[{"message":{"role":"assistant","content":"{\"body\":\"Hello\"}"}}]}"#;
    assert_eq!(parse_relay_envelope(ok).unwrap(), r#"{"body":"Hello"}"#);

    let truncated = br#"{"choices":[{"finish_reason":"length","message":{"role":"assistant","content":"partial"}}]}"#;
    assert_eq!(parse_relay_envelope(truncated), Err(INVALID));
    assert_eq!(parse_relay_envelope(b"not json"), Err(INVALID));

    assert!(map_http_status(200).is_ok());
    assert_eq!(map_http_status(402), Err(QUOTA));
    assert_eq!(map_http_status(429), Err(THROTTLED));
    assert!(map_http_status(401).is_err());
    assert!(map_http_status(409).is_err());
    assert!(map_http_status(413).is_err());
    assert!(map_http_status(422).is_err());
    assert!(map_http_status(502).is_err());
    assert!(map_http_status(503).is_err());
}

#[test]
fn saved_translations_cache_is_bounded_and_reuses_entries() {
    let mut cache = SavedTranslations::default();
    for i in 0..(MAX_SAVED_TRANSLATIONS + 5) {
        cache.insert(
            format!("digest-{i}"),
            TranslatedMessage { subject: None, body: format!("Body {i}"), source_language: Some("Spanish".into()), truncated: false },
        );
    }
    assert_eq!(cache.len(), MAX_SAVED_TRANSLATIONS);
    assert!(cache.get("digest-0").is_none());
    assert_eq!(cache.get(&format!("digest-{}", MAX_SAVED_TRANSLATIONS + 4)).unwrap().body, format!("Body {}", MAX_SAVED_TRANSLATIONS + 4));
}

#[test]
fn translator_reuses_saved_translations_and_evicts_excluded_messages() {
    let now = mailcraft_time::iso_to_timestamp("2026-10-14T16:00", 0).unwrap();
    let mut mailbox = mailcraft_engine::sample::mailbox(now, 0);
    let id = mailbox.messages.values().find(|m| !m.draft).unwrap().id;
    {
        let m = mailbox.message_mut(id).unwrap();
        m.subject = "Reunión mañana".into();
        m.body.html = None;
        m.body.text = "Hola equipo, por favor revisen el documento adjunto antes de mañana.".into();
    }
    let session = mailcraft_engine::Session::at(mailbox, now, 0);
    let mut app = MailApp::new(session, Default::default());
    let ctx = egui::Context::default();
    let mut translator = Translator::default();
    translator.prune(&app, &ctx);

    let m = app.session.mailbox.message(id).unwrap().clone();
    let excerpt = extract_source(&m).unwrap();
    let req = TranslationRequest {
        key: TargetKey { opening: app.session.openings(), account: m.account, message: m.id, digest: excerpt.digest },
        subject: excerpt.subject,
        body: excerpt.body,
        detected: Detection::Foreign(Language::Spanish),
        truncated: excerpt.truncated,
    };

    // First opt-in request produces a relay payload.
    let payload = translator.accept_request(&app, &ctx, req.clone());
    assert!(payload.is_some());

    // Completing stores the translation and publishes Ready.
    let translated = TranslatedMessage {
        subject: Some("Meeting tomorrow".into()),
        body: "Hello team, please review the attached document before tomorrow.".into(),
        source_language: Some("Spanish".into()),
        truncated: false,
    };
    translator.finish_pending(&app, &ctx, &req.key, Ok(translated.clone()));
    assert_eq!(status_for(&ctx, &req.key), Some(TranslationStatus::Ready(translated.clone())));

    // Second request for the same message reuses the saved translation with no new network payload.
    assert!(translator.accept_request(&app, &ctx, req.clone()).is_none());
    assert_eq!(status_for(&ctx, &req.key), Some(TranslationStatus::Ready(translated)));

    // Adding the sender to Never scan immediately evicts both UI status and saved cache.
    app.ui.never_scan.add(&m.from.email).unwrap();
    translator.prune(&app, &ctx);
    assert!(status_for(&ctx, &req.key).is_none());
    assert!(translator.accept_request(&app, &ctx, req.clone()).is_none());
    assert!(matches!(status_for(&ctx, &req.key), Some(TranslationStatus::Failed(_))));
}
