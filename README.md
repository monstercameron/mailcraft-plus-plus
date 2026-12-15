# MailCraft++

**We wanted a decent mail client we could open anywhere.** One that could tell a plane ticket from a fare sale, put a deadline where we'd actually see it, and help us fix one sentence without rewriting the whole email.

We built **Personal Mail** on [MailCraft](https://github.com/UCSLabs/mailcraft). It's a self-hosted web app for one Gmail account. **TypeSafe Jev** sorts incoming mail using categories you define. **GPT-6 Luna** writes two-line summaries, helps with replies and gives questionable junk a second look. You can use the inbox with both switched off.

[Run it locally](#try-it-locally) · [See what changed](#what-we-changed-in-mailcraft) · [Check what goes to each model](#what-leaves-the-server) · [Deploy with Docker](#deploy-on-your-own-host) · [Version 0.4.0](VERSION)

## See the deadline before you open the email

Switch the message list from **Preview** to **Summary**. Here's what the same two messages might look like in each mode.

| Sender and subject | Preview | Summary |
| --- | --- | --- |
| **Northline Air** · An update to your trip | Thank you for choosing Northline Air. We’re writing to let you know… | Flight moved up to 7:10 AM.<br>Check in by 6:25 at Terminal 2. |
| **Mira** · Monday planning | Hi, thanks for pulling everything together last week. I had a chance… | Send the revised agenda by Friday.<br>Include the two budget options. |

Luna works on visible rows, two at a time. Scrolling past a message leaves it unread. Open it and the saved **Summary** sits above the original text, even if you switch the list back to Preview. Replies and forwards leave the summary out.

Hover for half a second to read the full summary. You can turn this off under **File → Options → Mail**. **Copy summary** copies just the note. Collapse it to give the original message more space. An encrypted server cache serves repeat views across devices and combines simultaneous requests for the same summary.

Search for `has:summary` or `-has:summary` to see which loaded messages already have a summary. These searches pause automatic previews so the results stay put and browsing costs no credits.

## Tell Jev what belongs together

An airline can send you a booking, a receipt and a weekend sale from the same address. A sender rule puts all three in the same folder. In **Home → Neural Mail Filter → New category**, you can describe the difference.

> **Travel**<br>
> **What belongs here** · Trips I've actually booked<br>
> **Include** · Flight confirmations, hotel reservations, gate and schedule changes<br>
> **Exclude** · Fare alerts, loyalty offers and destination guides

In a live Jev check with two invented emails, a confirmed booking scored **96%** for Travel. A fare promotion scored **10%**. Those two scores illustrate the rule. Accuracy depends on your mail and guidance.

Jev scores each saved category independently. A paid flight booking can earn both **Travel** and **Receipts**. Every category at 75% or above applies, and the first matching MailCraft rule chooses the folder. Edit a category or delete a filing rule and MailCraft schedules a recheck of the messages it affected. You have a minute to finish editing or recreate a category. Another change resets that timer. The recheck uses the newest rules and preserves unrelated tags.

**Suggest categories** looks for recurring topics missing from your rules. It scans only the current page and local folders already in memory, using a built-in English topic list. Review the matching examples, edit the suggestions and save the ones you want. The wizard shows how many messages each suggestion adds and how many overlap.

### Go back a week, or start over

Open **Home → Neural Mail Filter → Filter older Gmail**. Choose **7 days** to try the rules on recent Inbox mail. MailCraft counts eligible messages before you spend credits. The browser works in batches while the Go relay fills missing bodies. Incoming mail takes priority. Pause and resume from the same panel.

**Resync All** has a separate confirmation. It rechecks the entire mirrored Gmail Inbox and previously filed messages in local custom folders and Archive. Review the estimate before starting. Both operations use Jev credits. Keep the editing tab open for processing. Neither operation moves mail in Gmail.

**Gmail keeps the originals.** Filing changes your view in Personal Mail. Jev can't create Gmail labels, archive the original or delete mail.

## Give borderline junk a second opinion

Enable **Move likely spam to Junk E-mail**, then **Ask Luna to review borderline junk**. The second check is optional. Luna sees the same excerpt and makes an independent decision without seeing Jev's score.

| Jev junk score | With both options on |
| --- | --- |
| Below 80% | Continue with category rules. |
| 80% to below 98% | Ask Luna. Confirmed junk goes to local Junk. Legitimate mail goes through filing. Uncertain answers, invalid results and timeouts leave the message in Inbox. |
| 98% or higher | Move directly to local Junk. Use **Not Junk** to correct a mistake. |

## Act on the email while you read it

- **Add to calendar.** Open a message that mentions a future date. Check the original phrase and local time, then open a prefilled appointment. You decide whether to save it. No one is invited automatically.
- **Reminders.** When a date has been detected, the message rises to the top of Inbox the day before and stays through the event day. **Dismiss** returns it to the usual order. Another date in the same email can still surface later.
- **Identity Scanner.** Opt in under Neural Mail Filter to research consequential first contacts. After junk screening, Luna checks a professional name and company domain against the official site, public LinkedIn pages and listings. Read a short assessment with sources above the message. Verify sensitive requests independently.
- **Quick copy.** View full verification codes and product keys in the reading pane and click **Copy** to copy the displayed value. The detector runs locally. Treat clipboard history as sensitive.
- **Never scan.** Add an exact address in **Home → Neural Mail Filter → Never scan**. Matched messages skip both model providers and local suggestions, dates and code detection. The address list follows you to your other devices.

## Rewrite just the part you selected

Highlight a sentence in a draft and right-click **Rewrite → Shorten**.

> **Selected** · I was wondering if you might be able to take a look at the attached proposal and get back to me with your thoughts by Friday.<br>
> **Suggested** · Could you review the attached proposal by Friday?

Choose **Polish**, **Shorten**, **Professional** or **Friendly**. Review the suggestion, then **Apply** or keep the original. **Ctrl+Z** undoes the change. For a new response, open **Home → Assistant → Draft reply** and edit the text you want to share before asking Luna. Use **Hide email addresses** to redact common addresses locally. Review the result before sending it to the model, especially if the email contains names or account details. **Show changes** highlights additions and strikes through removed words in a draft rewrite.

## Small things that save a trip out of the inbox

- A verification code shows its approximate age. A code from yesterday and one from a minute ago can look identical.
- Suggested appointments flag possible conflicts with your visible calendars before you save an event.
- A warning shows when replies would go to a different domain. For blocked images, **Which sites?** shows the hosts without contacting them.
- Search or sort the selected message’s server attachments by name or size and check the combined size before downloading anything.

## Read in English and reply in the same thread

Open a message in another language. MailCraft detects the language locally. Choose **Translate to English** to send a bounded excerpt to the configured model. Toggle the original back on to check names and wording. Replies and forwards use the original message.

**Reply** and **Reply All** use the existing editor. On a host without SMTP, [connect Gmail sending over HTTPS](PERSONAL-MAIL.md#gmail-sending-over-https) with a send-only Google permission. **Move to Gmail Trash** asks before moving a single Inbox message. Ordinary **Delete** is local. Neither Jev nor a category rescan moves mail to Gmail Trash.

[Privacy policy](PERSONAL-MAIL-PRIVACY.md)

## What we changed in MailCraft

We kept the Rust mail engine, command ribbon, reading pane and rule system. We added the Gmail connection, encrypted server cache and AI actions around those familiar controls.

- **A browser client with a small Go server.** MailCraft runs as WebAssembly. Go handles Gmail connections, storage and model traffic. Provider keys stay on the server.
- **A bounded inbox.** The browser loads up to 200 Inbox positions per page and fetches bodies on demand. Go gradually fills an encrypted SQLite cache and manages a separate 1 GB attachment cache. Search covers the loaded mail.
- **The same setup on another computer.** Sign in to the same server and your last saved theme, layout, Summary toggle, junk settings, categories and Jev refinements follow you. Wait for **Encrypted · Saved** before switching devices.
- **Lock the tab.** On a password-protected server, click the padlock when you step away. The server ends access after 15 minutes of inactivity or eight hours from sign-in. [How locking works](PERSONAL-MAIL.md#locking-the-screen)
- **Live updates.** Go checks Gmail about every five minutes, or sooner with **Sync Inbox**, and pushes changes to the open app over a WebSocket. Go can keep syncing with the browser closed. Jev catches up when you return.
- **Background filing.** Up to ten Jev requests run concurrently. Each has a 30-second timeout. Failed incoming jobs retry after 3, 9, 27 seconds and so on, up to a 15-minute interval. The encrypted queue survives a reload.
- **One activity indicator per message.** Hover the spinner beside a sender to see which jobs are running, even when filtering and summarizing overlap. A quiet footer notice flags exhausted AI credits.

**Current limits** · One owner, one editing tab at a time. Gmail holds the original Inbox messages. Read, starred and answered flags can sync back. Your custom folders, rules, drafts and summaries live in the encrypted store. [Read the storage and recovery guide](PERSONAL-MAIL.md#storage-and-recovery).

## What leaves the server

Leave provider keys unset to use the client without AI. To enable a feature, set its server-side key in the private `.env` file following [the example](.env.example) and recreate the container. Model calls can use paid API credits.

| Feature | Recipient and input |
| --- | --- |
| Category suggestions | Runs in the browser on loaded mail. No provider request. |
| Neural Mail Filter | TypeSafe Jev gets category guidance, sender, subject and up to 2,400 characters of visible text. Set `TYPESAFE_API_KEY`. |
| Optional second opinion | OpenAI Luna gets the sender, subject and same excerpt for borderline junk. Set `OPENAI_API_KEY`. |
| Summaries, rewrites and reply drafts | By default, OpenAI Luna gets the subject and up to 4,800 characters per visible list item in **Summary** mode, or the text submitted through the assistant. Set `OPENAI_API_KEY`. |

Attachments stay out of model requests. The relay encrypts cached message data with AES-256-GCM before writing to SQLite. A running server can read it, and some metadata remains visible on disk. Protect the host, browser session and backups.

## Try it locally

You need Linux with rootful Docker Engine, Compose, OpenSSL and permission to use `sudo`. From the repository root, run this once for a fresh installation. It creates a private key outside the checkout for the container user (UID 65532). It stops if a key or local configuration already exists.

```sh
(
  set -euC
  umask 077
  key_dir="$HOME/.config/personal-mail"
  key="$key_dir/mail.key"
  test ! -e .env && test ! -e "$key" || {
    echo "Existing installation detected. Keep your current key and .env." >&2
    exit 1
  }
  mkdir -p "$key_dir"
  chmod 700 "$key_dir"
  openssl rand -hex 32 > "$key"
  chmod 400 "$key"
  sudo chown 65532:65532 "$key"
  printf 'MAIL_KEY_PATH="%s"\n' "$key" > .env
  docker compose config --quiet
  docker compose up --build -d
)
```

Open the [sample inbox](http://127.0.0.1:8772/?sample) first. You can explore the interface using invented messages without entering an account or provider key. The default port accepts local connections without a password. Use it only on a trusted machine.

For your own mail, open [Personal Mail](http://127.0.0.1:8772/), choose **Connect Gmail**, enter your primary address and a [Google app password](https://myaccount.google.com/apppasswords), then choose **Sync Inbox**. The app password stays in process memory. A server restart requires a new sign-in. The status bar shows the running version.

**On subsequent starts**, run `docker compose up -d`. Back up the data volume and its key separately. Replacing the key makes the existing database unreadable.

## Deploy on your own host

1. Check outbound access to Gmail IMAP on port 993 and SMTP on 465. If the host blocks SMTP, set `MAIL_RECEIVE_ONLY=1` in `.env` before starting the service. This disables SMTP. Until you authorize Gmail HTTPS sending, messages remain in Outbox.
2. Set `MAIL_ORIGIN` to your exact HTTPS origin. For Linux, use [a mounted password verifier and SSH recovery](PERSONAL-MAIL.md#recovering-a-forgotten-owner-password). Alternatively set `RELAY_PASSWORD` to a unique random value of at least 24 characters.
3. Keep port 8772 on loopback. Put a reverse proxy in front of it, preserve the Host header and support WebSocket upgrades. Follow the [HTTPS and storage guide](PERSONAL-MAIL.md#private-https-site) before making it reachable.
4. Use the source build above or, once published, a versioned GitHub Container Registry image. For release `v0.4.0` the image name is `ghcr.io/monstercameron/mailcraft-plus-plus:0.4.0`. Verify the image digest before deploying.

## Build on it

Run the focused tests with synthetic messages. See the [operator guide](PERSONAL-MAIL.md) for the full build instructions and [agent guide](AGENTS.md) for release rules.

```sh
(cd relay && go test ./... && go vet ./...)
cargo test --locked -p mailcraft-web --test incoming --test message_activity --test neural_filter --test spam_filter
```

Please use invented messages and example domains in issues and tests. Keep real mail, keys, login details, logs and personal screenshots out of the repository.

## Credits and licensing

Personal Mail is an independent fork of [MailCraft v0.18.0](https://github.com/UCSLabs/mailcraft/releases/tag/v0.18.0). The MailCraft contributors built the Rust engine, formats, command system and interface. This fork adds the Gmail relay, encrypted cache, browser sync, assisted filing, summaries, rewriting and container deployment. UCS Labs does not sponsor or endorse this fork.

The upstream code is available under [MIT](LICENSE-MIT) or [Apache 2.0](LICENSE-APACHE). The Go relay uses MIT. See [NOTICE](NOTICE), [asset credits](ATTRIBUTION.md) and [trademarks](TRADEMARKS.md). The fork's [version](VERSION) is independent of upstream Cargo package versions.
