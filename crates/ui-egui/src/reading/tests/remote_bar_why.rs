// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! The pictures bar says why "Always download pictures from" can't be used when the server
//! didn't vouch for the sender (#1347). Addresses are invented.

use egui_kittest::kittest::Queryable;
use serde_json::json;

use super::{Host, app_with, png, says, select, web_message, window};

const ALWAYS: &str = "Always download pictures from news@shop.example";
const BESIDE: &str = "(the server didn't confirm the sender)";

fn pictures() -> Vec<String> {
    vec!["https://a.shop.example/p/0.png".to_string(), "https://a.shop.example/p/1.png".to_string()]
}

#[test]
fn a_remembered_sender_or_domain_gets_no_greyed_link() {
    for (senders, domains) in [(vec!["news@shop.example"], vec![]), (vec![], vec!["shop.example"])] {
        let mut unvouched = web_message(0, "news@shop.example", "Not vouched", &pictures());
        unvouched.headers.clear();
        let (mut app, ids) = app_with(vec![unvouched]);
        app.ui.picture_senders = senders.into_iter().map(String::from).collect();
        app.ui.picture_domains = domains.into_iter().map(String::from).collect();
        let _host = Host::answering(&mut app, |_| Ok(png(40, 30)));
        let mut harness = window(app, (1280.0, 800.0));
        select(&mut harness, ids[0]);
        // The bar says it is asked first, and offers nothing to remember.
        assert!(says(&harness, "You always download this sender's pictures"));
        assert!(!says(&harness, "Always download pictures from") && !says(&harness, "Always from @"));
        assert!(harness.state().hit.rect("alwaysDownloadPictures", ids[0]).is_none());
    }
}

#[test]
fn an_unvouched_sender_is_shown_greyed_out_without_the_domain() {
    let mut unvouched = web_message(0, "news@shop.example", "Not vouched", &pictures());
    unvouched.headers.clear();
    let vouched = web_message(1, "news@shop.example", "Vouched", &pictures());
    let junk = web_message(2, "news@shop.example", "Junk", &pictures());
    let mut junk_unvouched = web_message(3, "news@shop.example", "Junk, not vouched", &pictures());
    junk_unvouched.headers.clear();
    let (mut app, ids) = app_with(vec![unvouched, vouched, junk, junk_unvouched]);
    app.execute("mail.junk", json!({"ids": [ids[2], ids[3]]})).unwrap();
    let _host = Host::answering(&mut app, |_| Ok(png(40, 30)));
    let mut harness = window(app, (1280.0, 800.0));

    // Not vouched for: the option is there, can't be clicked, and the domain's is not there.
    select(&mut harness, ids[0]);
    assert!(says(&harness, "Pictures not downloaded."));
    assert!(says(&harness, ALWAYS));
    assert!(!says(&harness, "Always from @shop.example"));
    assert!(harness.state().hit.rect("alwaysDownloadPictures", ids[0]).is_none());
    assert!(harness.state().hit.rect("alwaysDownloadPicturesDomain", ids[0]).is_none());
    assert!(harness.state().hit.rect("downloadPictures", ids[0]).is_some());
    assert!(harness.state().ui.picture_senders.is_empty());

    // Vouched for: both, and both can be used.
    select(&mut harness, ids[1]);
    assert!(says(&harness, ALWAYS) && says(&harness, "Always from @shop.example"));
    assert!(harness.state().hit.rect("alwaysDownloadPictures", ids[1]).is_some());
    assert!(harness.state().hit.rect("alwaysDownloadPicturesDomain", ids[1]).is_some());

    // Junk E-mail, vouched for or not: neither.
    for id in [ids[2], ids[3]] {
        select(&mut harness, id);
        assert!(!says(&harness, "Always download pictures from") && !says(&harness, "Always from @"));
        assert!(harness.state().hit.rect("alwaysDownloadPictures", id).is_none());
        assert!(harness.state().hit.rect("downloadPictures", id).is_some());
    }
}

/// Pointing at the greyed option shows why it can't be used (#1386), and without pointing the
/// option is still there to read.
#[test]
fn pointing_at_the_greyed_option_says_why() {
    let mut unvouched = web_message(0, "news@shop.example", "Not vouched", &pictures());
    unvouched.headers.clear();
    let (mut app, ids) = app_with(vec![unvouched]);
    let _host = Host::answering(&mut app, |_| Ok(png(40, 30)));
    let mut harness = window(app, (1280.0, 800.0));
    select(&mut harness, ids[0]);
    let why = "Your mail server didn't confirm that this message came from news@shop.example";
    assert!(!says(&harness, why), "the reason is a tooltip, not on the bar");
    // (As for a link that can be clicked, whose tip shows the same way.)
    point_at(&mut harness, "Download pictures");
    assert!(says(&harness, "Show this message's pictures, this once"), "a tip shows when pointed at");
    point_at(&mut harness, ALWAYS);
    assert!(says(&harness, why), "pointing at the option says why");
    // Without pointing, a few words beside it say why; pointing at them says it whole.
    point_at(&mut harness, "Download pictures");
    assert!(!says(&harness, why));
    assert!(says(&harness, BESIDE));
    point_at(&mut harness, BESIDE);
    assert!(says(&harness, why), "pointing at the words beside it says why");
}

/// Rest the pointer on what says `label` for long enough for its tip to show.
fn point_at(harness: &mut super::Window, label: &str) {
    let at = harness.get_by_label(label).rect().center();
    harness.event(egui::Event::PointerMoved(at));
    harness.run_steps(60);
}

#[test]
fn blocked_picture_sites_show_hosts_without_asking_for_pictures() {
    for can_download in [false, true] {
        let urls = vec![
            "https://photos.example.org:8443/first-private.png?code=secret".to_string(),
            "https://PHOTOS.example.org/second-private.png".to_string(),
            "https://static.example.org/other.png".to_string(),
        ];
        let msg = web_message(0, "news@shop.example", "A picture", &urls);
        let (mut app, ids) = app_with(vec![msg]);
        let host = can_download.then(|| Host::answering(&mut app, |_| Ok(png(40, 30))));
        let mut harness = window(app, (1280.0, 900.0));
        select(&mut harness, ids[0]);
        assert!(!says(&harness, "photos.example.org"));
        let at = harness.get_by_label("Which sites?").rect().center();
        super::click_at(&mut harness, at);
        assert_eq!(harness.query_all_by_label_contains("photos.example.org").count(), 1);
        assert!(says(&harness, "static.example.org"));
        assert!(!says(&harness, "private.png") && !says(&harness, "secret") && !says(&harness, "8443"));
        let at = harness.get_by_label("Hide sites").rect().center();
        super::click_at(&mut harness, at);
        assert!(!says(&harness, "photos.example.org"));
        if let Some(host) = host {
            assert!(host.asked().is_empty());
        }
    }
}

#[test]
fn picture_site_extraction_strips_sensitive_parts_and_bounds_input_and_display() {
    use std::sync::Arc;

    use super::super::remote::{MAX_PREVIEW_HOST_CHARS, MAX_PREVIEW_HOSTS, MAX_PREVIEW_URLS, collect_sites, extract_host};

    assert_eq!(extract_host("https://alice:pass@CDN.Shop.Example:8443/private/track.png?token=tok123&u=1#frag").as_deref(), Some("cdn.shop.example"));
    assert_eq!(extract_host("https://trusted.example@tracker.example/pixel.gif").as_deref(), Some("tracker.example"));
    assert_eq!(extract_host("HTTP://CDN.Shop.Example./a.png").as_deref(), Some("cdn.shop.example"));
    assert_eq!(extract_host("http://192.0.2.10:8080/a.png").as_deref(), Some("192.0.2.10"));
    assert_eq!(extract_host("https://user:pw@[2001:db8::1]:8443/a.png?k=v").as_deref(), Some("[2001:db8::1]"));
    assert_eq!(extract_host("https://p\u{0430}ypal.example/logo.png").as_deref(), Some("xn--pypal-4ve.example"));

    let long_query = format!("https://longquery.example/img.png?token={}", "a".repeat(10_000));
    assert_eq!(extract_host(&long_query).as_deref(), Some("longquery.example"));

    let over_auth = format!("https://{}@tracker.example/a.png", "a".repeat(3_000));
    let over_link = format!("https://overlimit.example/{}", "a".repeat(mailcraft_link::MAX_LINK + 1));
    for bad in [
        "",
        "data:image/png;base64,AA==",
        "cid:logo@shop.example",
        "javascript:alert(1)",
        "ftp://files.example/a.png",
        "https://good.example\\evil.example/a.png",
        "https://good.example /a.png",
        "https://evil.\u{202e}moc.example/a.png",
        "https://[not-a-host/a.png",
        over_auth.as_str(),
        over_link.as_str(),
    ] {
        assert_eq!(extract_host(bad), None, "unexpected host for {bad:?}");
    }

    // Deduplication, reading order, unreadable count, and display bounds.
    let long_sub = format!("https://{}.tracker.example/p.png", "sub1234567.".repeat(12).trim_end_matches('.'));
    let mut urls: Vec<Arc<str>> = vec![
        Arc::from("https://user:pass@First.Example:8443/a.png?token=secret"),
        Arc::from("http://first.example./b.png"),
        Arc::from("https://[bad/token=leak"),
        Arc::from(long_sub),
    ];
    for i in 0..MAX_PREVIEW_URLS + 5 {
        urls.push(Arc::from(format!("https://host-{i}.shop.example/p/{i}.png?k=v")));
    }
    let preview = collect_sites(&urls, 0);
    assert_eq!(preview.hosts.len(), MAX_PREVIEW_HOSTS);
    assert_eq!(preview.hosts[0], "first.example");
    assert!(preview.hosts[1].chars().count() <= MAX_PREVIEW_HOST_CHARS);
    assert!(preview.hosts[1].ends_with(".tracker.example"));
    assert_eq!(preview.unreadable, 1);
    assert!(preview.truncated_input);
    assert!(preview.more > 0);
    for host in &preview.hosts {
        assert!(!host.contains("user") && !host.contains("pass") && !host.contains("secret") && !host.contains("8443"));
        assert!(!host.contains("leak") && !host.contains('/') && !host.contains('?'));
    }

    // Omissions from `doc.remote_left_out` are reported even with a single parsed host.
    let left_out = collect_sites(&[Arc::from("https://one.shop.example/a.png")], 3);
    assert_eq!(left_out.hosts, vec!["one.shop.example"]);
    assert_eq!(left_out.more, 0);
    assert_eq!(left_out.unreadable, 0);
    assert!(left_out.truncated_input);
}

#[test]
fn picture_sites_preview_is_lazy_cached_bounded_and_hidden_when_allowed() {
    use std::sync::Arc;

    use mailcraft_model::Message;

    use super::super::Place;
    use super::super::remote::{Access, MAX_SITES_CACHE, MAX_SITES_OPEN, RemotePictures, access};
    use super::super::view::Doc;

    let urls = vec![
        "https://alice:topsecret@cdn.shop.example:8443/banner.png?token=tok999".to_string(),
        "https://CDN.Shop.Example./hero.png".to_string(),
        // Must be syntactically valid so `mailcraft_html::is_safe_url` retains it, while its
        // authority exceeds the 2048-byte preview origin budget (staying under the 64KiB parser limit).
        format!("https://{}@tracker.example/rawsecret", "a".repeat(2200)),
    ];
    let msg = web_message(0, "news@shop.example", "Lazy preview", &urls);
    let (mut app, ids) = app_with(vec![msg]);
    let host = Host::answering(&mut app, |_| Ok(png(40, 30)));
    let mut harness = window(app, (1280.0, 900.0));
    select(&mut harness, ids[0]);

    // Collapsed by default: zero URL parsing across multiple frames, no downloads or URL opens.
    harness.run_steps(6);
    assert_eq!(harness.state().remote_pictures.sites_parses(), 0);
    assert!(!says(&harness, "cdn.shop.example"));
    assert!(host.asked().is_empty());

    // Expanding parses once, shows only sanitized hosts, never opens URLs or changes permissions.
    let at = harness.get_by_label("Which sites?").rect().center();
    super::click_at(&mut harness, at);
    assert_eq!(super::opened(&harness.output().platform_output.commands), 0);
    assert_eq!(harness.state().remote_pictures.sites_parses(), 1);
    assert!(says(&harness, "cdn.shop.example"));
    assert!(says(&harness, "(1 address couldn't be read)"));
    assert!(!says(&harness, "alice") && !says(&harness, "topsecret") && !says(&harness, "tok999"));
    assert!(!says(&harness, "8443") && !says(&harness, "banner.png") && !says(&harness, "rawsecret"));
    assert!(host.asked().is_empty());
    assert!(!harness.state().ui.download_pictures);
    assert!(harness.state().ui.picture_senders.is_empty());
    assert!(harness.state().ui.picture_domains.is_empty());
    let m = harness.state().session.mailbox.message(ids[0]).unwrap();
    assert_eq!(access(harness.state(), m), Access::Blocked);

    // Subsequent frames while expanded reuse the cached preview without re-parsing.
    harness.run_steps(10);
    assert_eq!(harness.state().remote_pictures.sites_parses(), 1);

    // Clicking a displayed host label opens no link and starts no download.
    let host_at = harness.get_by_label("cdn.shop.example").rect().center();
    super::click_at(&mut harness, host_at);
    assert_eq!(super::opened(&harness.output().platform_output.commands), 0);
    assert!(host.asked().is_empty());

    // Once pictures are allowed, the preview toggle is no longer shown.
    let download = harness.state().hit.rect("downloadPictures", ids[0]).unwrap().center();
    super::click_at(&mut harness, download);
    harness.run_steps(6);
    assert!(!says(&harness, "Which sites?") && !says(&harness, "Hide sites"));

    // Messages exceeding `MAX_PER_MESSAGE` (`doc.remote_left_out > 0`) report omitted pictures.
    let many: Vec<String> = (0..super::super::remote::MAX_PER_MESSAGE + 2).map(|i| format!("https://cdn.shop.example/p/{i}.png")).collect();
    let overflow_msg = web_message(1, "news@shop.example", "Many pictures", &many);
    let (overflow_app, overflow_ids) = app_with(vec![overflow_msg]);
    let mut overflow_harness = window(overflow_app, (1280.0, 900.0));
    select(&mut overflow_harness, overflow_ids[0]);
    let at = overflow_harness.get_by_label("Which sites?").rect().center();
    super::click_at(&mut overflow_harness, at);
    assert!(says(&overflow_harness, "cdn.shop.example"));
    assert!(says(&overflow_harness, "(more pictures were not checked)"));

    // Memory bounds on toggle state and parsed preview cache.
    let mut state = RemotePictures::default();
    let doc = Doc { remote: vec![Arc::from("https://a.shop.example/p.png")], ..Doc::default() };
    for i in 0..MAX_SITES_OPEN + 10 {
        let m = Message { id: i as u64, subject: format!("Msg {i}"), ..Message::default() };
        state.toggle_sites_for_test(&m, Place::Pane);
        state.cache_sites_for_test(&m, &doc);
    }
    assert_eq!(state.sites_open_len(), MAX_SITES_OPEN);
    assert_eq!(state.sites_cache_len(), MAX_SITES_CACHE);
    state.let_go(&harness.ctx);
    assert_eq!(state.sites_cache_len(), 0);
}
