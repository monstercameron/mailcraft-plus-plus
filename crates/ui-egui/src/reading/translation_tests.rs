// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
use super::*;

#[test]
fn detects_common_latin_languages_and_english_conservatively() {
    assert_eq!(
        detect_language("Project update", "Hello team, please review the attached schedule before tomorrow's meeting. Thanks!"),
        Detection::English
    );
    // English email mentioning foreign proper names and accented words must stay English.
    assert_eq!(
        detect_language("Meeting with François and José", "Please send the café receipt from Zürich to Müller before our meeting tomorrow."),
        Detection::English
    );

    let cases = [
        (
            "Reunión mañana",
            "Hola equipo, por favor revisen el correo adjunto para la reunión de mañana. Muchas gracias y saludos.",
            Language::Spanish,
        ),
        (
            "Réunion demain",
            "Bonjour, merci beaucoup pour votre message. Veuillez trouver la pièce jointe pour notre réunion demain. Cordialement.",
            Language::French,
        ),
        (
            "Termin morgen",
            "Guten Tag, vielen Dank für Ihre Nachricht. Bitte prüfen Sie den Anhang für unseren Termin morgen. Mit freundlichen Grüßen.",
            Language::German,
        ),
        (
            "Riunione domani",
            "Buongiorno, grazie mille per il vostro messaggio. Trovate il documento allegato per la riunione di domani. Cordiali saluti.",
            Language::Italian,
        ),
        (
            "Reunião amanhã",
            "Olá equipe, muito obrigado pela mensagem. Por favor, verifiquem o documento em anexo para nossa reunião amanhã. Abraços.",
            Language::Portuguese,
        ),
        (
            "Vergadering morgen",
            "Beste collega, bedankt voor uw bericht. Hierbij stuur ik de bijlage voor onze vergadering van vandaag. Met vriendelijke groeten.",
            Language::Dutch,
        ),
        (
            "Spotkanie jutro",
            "Dzień dobry, bardzo dziękuję za wiadomość. Proszę sprawdzić dokument w załączniku przed jutrzejszym spotkaniem. Pozdrawiam.",
            Language::Polish,
        ),
        (
            "Toplantı yarın",
            "Merhaba, mesajınız için çok teşekkürler. Lütfen yarınki toplantı için ekli belgeyi inceleyin. İyi günler ve saygılar.",
            Language::Turkish,
        ),
        ("Möte imorgon", "Hej, tack för ditt meddelande. Jag har bifogat dokumentet för vårt möte imorgon. Vänliga hälsningar.", Language::Swedish),
        ("Møte imorgen", "Hei, takk for meldingen din. Jeg har vedlagt dokumentet for vårt møte imorgen. Vennlig hilsen.", Language::Norwegian),
        ("Møde imorgen", "Hej, tak for din besked. Jeg har vedhæftet dokumentet til vores møde imorgen. Venlig hilsen.", Language::Danish),
        (
            "Întâlnire mâine",
            "Bună ziua, mulțumesc foarte mult pentru mesaj. Vă rog să verificați documentul atașat pentru întâlnirea de mâine.",
            Language::Romanian,
        ),
        (
            "Schůzka zítra",
            "Dobrý den, děkuji za vaši zprávu. Prosím podívejte se na dokument v příloze před zítřejší schůzkou. S pozdravem.",
            Language::Czech,
        ),
        (
            "Rapat besok",
            "Selamat pagi, terima kasih atas pesan Anda. Mohon periksa lampiran ini untuk rapat kita besok. Salam hormat.",
            Language::Indonesian,
        ),
        (
            "Cuộc họp ngày mai",
            "Xin chào anh chị, cảm ơn đã gửi tin nhắn. Vui lòng xem tài liệu cho cuộc họp ngày mai nhé. Trân trọng.",
            Language::Vietnamese,
        ),
    ];

    for (subject, body, expected) in cases {
        assert_eq!(detect_language(subject, body), Detection::Foreign(expected), "failed for {expected:?}");
    }
}

#[test]
fn detects_common_non_latin_scripts_conservatively() {
    let cases = [
        ("明日の会議", "お世話になっております。明日の会議の資料を添付しました。よろしくお願いいたします。", Language::Japanese),
        ("明天的会议", "你好，请查看附件中的报告，我们明天下午三点开会讨论项目进度。谢谢。", Language::Chinese),
        ("내일 회의 안내", "안녕하세요. 내일 오후 회의 자료를 첨부했습니다. 확인 부탁드립니다. 감사합니다.", Language::Korean),
        ("Встреча завтра", "Здравствуйте! Спасибо за письмо. Пожалуйста, посмотрите документ для нашей встречи завтра.", Language::Russian),
        ("Зустріч завтра", "Вітаю! Дякую за лист. Будь ласка, перегляньте документ для нашої зустрічі завтра.", Language::Ukrainian),
        ("Συνάντηση αύριο", "Καλημέρα, σας ευχαριστώ για το μήνυμα. Παρακαλώ δείτε το συνημμένο αρχείο για τη συνάντηση.", Language::Greek),
        ("اجتماع غدا", "مرحبا، شكرا لك على الرسالة. يرجى مراجعة الملف المرفق قبل الاجتماع غدا.", Language::Arabic),
        ("פגישה מחר", "שלום, תודה רבה על ההודעה. אנא בדוק את המסמך המצורף לפני הפגישה מחר.", Language::Hebrew),
        (
            "कल की बैठक",
            "नमस\u{094d}ते, आपके संदेश के लिए धन\u{094d}यवाद\u{0964} कृपया कल की बैठक से पहले संलग\u{094d}न दस\u{094d}तावेज\u{093c} देखें\u{0964}",
            Language::Hindi,
        ),
        (
            "การประชุมพรุ\u{0e48}งนี\u{0e49}",
            "สวัสดีครับ ขอบคุณสำหรับข\u{0e49}อความ กรุณาตรวจสอบเอกสารแนบก\u{0e48}อนการประชุมพรุ\u{0e48}งนี\u{0e49}",
            Language::Thai,
        ),
    ];

    for (subject, body, expected) in cases {
        assert_eq!(detect_language(subject, body), Detection::Foreign(expected), "failed for {expected:?}");
    }
}

#[test]
fn uncertain_short_mixed_or_technical_mail_falls_back_to_unknown() {
    assert_eq!(detect_language("", ""), Detection::Unknown);
    assert_eq!(detect_language("12345", "https://example.org/order_9931 foo@example.org"), Detection::Unknown);
    assert_eq!(detect_language("OK", "Thanks"), Detection::Unknown);
    assert_eq!(detect_language("Hola", "OK"), Detection::Unknown);
    // Bilingual message with equal English and Spanish signal should not guess.
    assert_eq!(
        detect_language(
            "Update / Actualización",
            "Hello team, please review the attached schedule tomorrow. Hola equipo, por favor revisen el correo adjunto mañana."
        ),
        Detection::Unknown
    );
    // Persian text in Arabic script stays Unknown rather than being mislabeled as Arabic.
    assert_eq!(detect_language("جلسه فردا", "سلام، لطفاً فایل پیوست را پیش از جلسه بررسی کنید. ممنون."), Detection::Unknown);
}

#[test]
fn hostile_and_oversized_inputs_never_panic_and_respect_bounds() {
    let long_subject = "é".repeat(MAX_SUBJECT_CHARS + 50);
    let long_body = format!("{} {}\0\u{fffc}", "日本語テスト".repeat(1_200), "Hola amigos ".repeat(800));
    let mut m = Message::default();
    m.id = 7;
    m.subject = long_subject;
    m.body.text = long_body;

    let excerpt = extract_source(&m).unwrap();
    assert!(excerpt.truncated);
    assert!(excerpt.subject.chars().count() <= MAX_SUBJECT_CHARS);
    assert!(excerpt.subject.len() <= MAX_SUBJECT_BYTES);
    assert!(excerpt.body.len() <= MAX_BODY_BYTES);
    assert!(!excerpt.body.contains('\0'));
    assert!(!excerpt.body.contains('\u{fffc}'));
    assert_eq!(detect_language(&excerpt.subject, &excerpt.body), Detection::Foreign(Language::Japanese));
}

#[test]
fn code_protection_and_eligibility_exclusions_match_reading_guards() {
    let now = mailcraft_time::iso_to_timestamp("2026-10-14T16:00", 0).unwrap();
    let mut mailbox = mailcraft_engine::sample::mailbox(now, 0);
    let id = mailbox.messages.values().find(|m| !m.draft).unwrap().id;
    let m = mailbox.message_mut(id).unwrap();
    m.subject = "Código de verificación".into();
    m.body.html = None;
    m.body.text = "Hola, tu verification code es 482910 para iniciar sesión.".into();
    let msg = Arc::new(m.clone());

    let excerpt = extract_source(&msg).unwrap();
    assert!(excerpt.has_code);

    let session = mailcraft_engine::Session::at(mailbox, now, 0);
    let mut app = MailApp::new(session, Default::default());
    assert!(eligible(&app, &msg, Place::Pane, true));
    assert!(eligible(&app, &msg, Place::Window(1), true));
    assert!(!eligible(&app, &msg, Place::Quote, true));
    assert!(!eligible(&app, &msg, Place::Preview, true));
    assert!(!eligible(&app, &msg, Place::Pane, false));

    let mut draft = (*msg).clone();
    draft.draft = true;
    assert!(!eligible(&app, &draft, Place::Pane, true));

    let mut sealed = (*msg).clone();
    sealed.parts_sealed = true;
    assert!(!eligible(&app, &sealed, Place::Pane, true));

    app.ui.never_scan.add(&msg.from.email).unwrap();
    assert!(!eligible(&app, &msg, Place::Pane, true));
}

fn run_reading_frame(app: &mut MailApp, ctx: &egui::Context, m: &Arc<Message>, place: Place) -> bool {
    let mut showing_translation = false;
    ctx.run_ui(egui::RawInput::default(), |ui| {
        showing_translation = show(app, ui, m, place, 640.0);
    })
    .drop_without_applying_deltas();
    showing_translation
}

#[test]
fn reading_pane_is_opt_in_shows_original_on_progress_and_error_and_toggles_cleanly() {
    let now = mailcraft_time::iso_to_timestamp("2026-10-14T16:00", 0).unwrap();
    let mut mailbox = mailcraft_engine::sample::mailbox(now, 0);
    let id = mailbox.messages.values().find(|m| !m.draft).unwrap().id;
    {
        let m = mailbox.message_mut(id).unwrap();
        m.subject = "Reunión del proyecto".into();
        m.body.html = None;
        m.body.text = "Hola equipo, por favor revisen los documentos antes de nuestra reunión mañana. Muchas gracias.".into();
        m.list_summary = Some("Original saved summary".into());
    }
    let original = Arc::new(mailbox.message(id).unwrap().clone());
    let session = mailcraft_engine::Session::at(mailbox, now, 0);
    let mut app = MailApp::new(session, Default::default());
    let ctx = egui::Context::default();
    set_host_enabled(&ctx, true);

    // Opening a foreign message never triggers an automatic translation request.
    assert!(!run_reading_frame(&mut app, &ctx, &original, Place::Pane));
    assert!(take_request(&ctx).is_none());

    let excerpt = extract_source(&original).unwrap();
    let key = TargetKey { opening: app.session.openings(), account: original.account, message: original.id, digest: excerpt.digest };

    // Progress state keeps the original body visible.
    set_status(&ctx, key.clone(), TranslationStatus::Translating);
    assert!(!run_reading_frame(&mut app, &ctx, &original, Place::Pane));

    // Error state keeps the original body visible.
    set_status(&ctx, key.clone(), TranslationStatus::Failed("Relay unavailable".into()));
    assert!(!run_reading_frame(&mut app, &ctx, &original, Place::Pane));

    // Ready state shows translation by default, and toggling back shows original while keeping cached status.
    let translated = TranslatedMessage {
        subject: Some("Project meeting".into()),
        body: "Hello team, please review the documents before our meeting tomorrow. Thank you very much.".into(),
        source_language: Some("Spanish".into()),
        truncated: false,
    };
    set_status(&ctx, key.clone(), TranslationStatus::Ready(translated.clone()));
    assert!(run_reading_frame(&mut app, &ctx, &original, Place::Pane));

    set_show_translation_pref(&ctx, Place::Pane, key.clone(), false);
    assert!(!run_reading_frame(&mut app, &ctx, &original, Place::Pane));
    assert_eq!(status_for(&ctx, &key), Some(TranslationStatus::Ready(translated)));

    set_show_translation_pref(&ctx, Place::Pane, key.clone(), true);
    assert!(run_reading_frame(&mut app, &ctx, &original, Place::Pane));

    // Original message and its saved preview summary are completely untouched.
    let live = app.session.mailbox.message(id).unwrap();
    assert_eq!(live.subject, "Reunión del proyecto");
    assert_eq!(live.body.text, original.body.text);
    assert_eq!(live.list_summary.as_deref(), Some("Original saved summary"));

    // Forgetting clears all temporary state cleanly.
    forget(&ctx);
    assert!(status_for(&ctx, &key).is_none());
}
