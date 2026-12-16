# MailCraft++

**We wanted a decent mail client we could open anywhere.** One that could tell a plane ticket from a fare sale, put a deadline where we'd actually see it, and help us fix one sentence without rewriting the whole email.

We built **Personal Mail** on [MailCraft](https://github.com/UCSLabs/mailcraft). It's a self-hosted web app for one Gmail account. **TypeSafe Jev** sorts incoming mail using categories you define. **GPT-6 Luna** writes two-line summaries, helps with replies and gives questionable junk a second look. You can use the inbox with both switched off.

[Run it locally](#try-it-locally) · [Explore Smart tools](#ask-25-focused-questions-about-your-mail) · [See what changed](#what-we-changed-in-mailcraft) · [Check what goes to each model](#what-leaves-the-server) · [Deploy with Docker](#deploy-on-your-own-host) · [Android app](https://github.com/monstercameron/mailcraft-plus-plus-mobile) · [Current version](VERSION)

## Desktop and Android

A supplier changes a quote. On desktop, the summary shows the new price and the reading pane offers to add the cutoff to your calendar. On Android, the same example appears under **Urgent deadlines**. All screenshots use fictional messages, addresses and codes. Select an image to see it full size.

[![Personal Mail on desktop with an important message, a saved summary and a calendar suggestion](docs/personal-mail/desktop-inbox.jpg)](docs/personal-mail/desktop-inbox.jpg)

### Android reader

**[MailCraft++ Mobile](https://github.com/monstercameron/mailcraft-plus-plus-mobile)** is the companion Android repository. Start there for the standalone source, [build instructions](https://github.com/monstercameron/mailcraft-plus-plus-mobile#build-the-app) and [emulator tests with fictional mail](https://github.com/monstercameron/mailcraft-plus-plus-mobile/blob/main/docs/testing.md). **All Mail** on web and Android combines synced Inbox, Archive and privately filed messages in date order. **Unread** reaches across Inbox pages. Pull down from the top of a list on a touchscreen to refresh. On Android, **Private Folders** shows unread and read counts. Open a folder and choose **Unread** to find unread messages across every page, or **All** to return to the full folder. This repository supplies the Go relay, the `/reader/v1` API and the Rust libraries used on the phone.

The Android app connects to one synced Gmail account. Use the pencil to compose. While reading, reply, reply all, forward the visible text, mark a message important, change its read status or move it to Gmail Trash. Message actions require Android and relay v0.20.0 or later. Sending uses the same Gmail HTTPS authorization as the web app. With relay v0.21.0 and Mobile v0.23.0, you can add Bcc recipients and attach up to five files (5 MiB total). Unfinished drafts stay encrypted on the phone. Search can combine sender, subject, read status and date ranges, for example `from:team subject:quote is:unread`. Long-press an Inbox row to preview and save a private filing decision. Read important mail, check a deadline, search across filed mail or copy a recent code. HTML mail uses native formatting. Images stay hidden until you approve them once or remember a choice for that email. Stay signed in on this phone, or enable **Lock on exit** to unlock with a supported fingerprint, face or owner sign-in. Enable the bell for battery-conscious background checks and a private new-mail notification that hides message details. These screens were rendered by Jetpack Compose on an ARM64 emulator.

| Inbox and deadlines | Summary and original | Search | Verification codes |
|:---:|:---:|:---:|:---:|
| [![Inbox with urgent deadlines and recent codes](docs/personal-mail/android-inbox.png)](docs/personal-mail/android-inbox.png) | [![Dark reading pane with a deadline and the saved summary](docs/personal-mail/android-detail.png)](docs/personal-mail/android-detail.png) | [![Searching for Harbor returns a message and a matching code](docs/personal-mail/android-search.png)](docs/personal-mail/android-search.png) | [![Codes list with age, source and Copy buttons](docs/personal-mail/android-codes.png)](docs/personal-mail/android-codes.png) |

### Desktop tools

| Neural Mail Filter | Smart tools |
|:---:|:---:|
| [![Category totals, destination folders and spam controls](docs/personal-mail/desktop-filter.jpg)](docs/personal-mail/desktop-filter.jpg) | [![Smart tools showing masked excerpts for review before sharing](docs/personal-mail/desktop-smart-tools.jpg)](docs/personal-mail/desktop-smart-tools.jpg) |

<details>
<summary>Native desktop app · Mail and Calendar in light mode</summary>

The original MailCraft desktop client has its own account setup. The Personal Mail browser app and Android reader use the Go relay.

| Mail | Calendar |
|:---:|:---:|
| [![Native desktop mail with folders, message list and reading pane](docs/images/mail-light.png)](docs/images/mail-light.png) | [![Native desktop calendar in week view](docs/images/calendar-week.png)](docs/images/calendar-week.png) |

</details>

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

Jev scores each saved category independently. A paid flight booking can earn both **Travel** and **Receipts**. Every category at 75% or above applies, and the first matching MailCraft rule chooses the folder. Changing the destination, renaming a category or deleting a filing rule schedules a recheck of affected mail. Refining the description or examples alone leaves earlier decisions alone. You have a minute to finish editing or recreate a category. Another change resets that timer. The recheck uses the newest rules and preserves unrelated tags.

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

## Ask 25 focused questions about your mail

Open **Home → Smart tools** and choose an on-demand review of bounded loaded items or messages you select. Inspect the masked preview, then review the answer and its message citations. Smart tools do not send, file, schedule or otherwise act on your behalf.

- **Inbox briefing** prioritizes mail with reasons, groups related updates across senders, finds overdue or unanswered requests, surfaces follow-ups waiting on others and answers free-text questions with message references.
- **Conversation review** builds a timeline, separates decisions from proposals, compares terms, lists unresolved questions and owners, and extracts commitments and dates.
- **Reading cards** review bills, subscriptions, shipments, itinerary changes and account-security notices.
- **Draft review** finds unanswered questions, assesses tone, flags unsupported claims, checks for missing attachments by count and type, and reviews recipient privacy.
- **Reply planning** compares options with different commitments, drafts clarifications, suggests meeting times in local free windows, prepares agendas and writes handoff briefs.

Smart tools send only the bounded message context needed for the selected review through Go to the configured model. MailCraft masks common addresses, links, long number runs and recognizable credential patterns locally before showing the preview. This is best effort, not a guarantee that every personal detail is removed. Attachments are not included.

## Learned Filing

If a newsletter lands in Inbox, open it and choose **File similar**. On Android you can also long-press the row. Choose an existing private category or **Keep in Inbox**. Start with one message, follow a thread by its message IDs, match an exact sender, or narrow that sender to a phrase in the subject.

- Preview the count and sample subjects before you commit. Including other Inbox messages and remembering the match for future arrivals are separate choices.
- Start from a category with **Neural Mail Filter → Find missed mail** on the web. Pick a suggested sender who appears both in that category and in Inbox, or type an address.
- Use **Learned Filing** under Neural Mail Filter on the web or Folders on Android to undo the last batch or forget a future match. Forgetting preserves existing assignments.

The relay checks the current Inbox and protects earlier decisions. Each batch covers up to 500 matches. These previews and corrections use no model credits. New matches run when the editing web client processes automatic filtering. Conflicting matches stay in Inbox. Separate spam checks can still run. Android shows approved moves while the web client catches up. Gmail labels and folders stay untouched.

## Learned Important

Use **Important** to mark or unmark one message. A six-second countdown gives you time to choose **Only this message**. You can add an optional **Why?** note and choose whether the rule should match similar mail or all future mail from that sender. If you continue, the configured assistant receives one masked excerpt from this message, your mark or unmark choice and your optional reason. MailCraft saves an inspectable rule and checks future messages locally. Right-click **Important** and choose **Test on loaded mail** to see how many of up to 40 other messages from that sender match a rule. MailCraft also counts disagreements with your manual choices. The test runs locally, makes no AI requests and changes no mail.

Topic rules beat sender-wide defaults. If two rules have the same strength, the latest correction wins. For example, a failed mortgage payment can match a declined payment without starring a receipt from the same lender. Manual decisions always win. This learning changes only Personal Mail and leaves Gmail unchanged.

## Small things that save a trip out of the inbox

- A verification code shows its approximate age. A code from yesterday and one from a minute ago can look identical.
- Suggested appointments flag possible conflicts with your visible calendars before you save an event.
- A warning shows when replies would go to a different domain. For blocked images, **Which sites?** shows the hosts without contacting them.
- Search or sort the selected message’s server attachments by name or size and check the combined size before downloading anything.

## Read in English and reply in the same thread

Open a message in another language. MailCraft detects the language locally. Choose **Translate to English** to send a bounded excerpt to the configured model. Toggle the original back on to check names and wording. Replies and forwards use the original message.

**Reply** and **Reply All** use the existing editor. On a host without SMTP, [connect Gmail sending over HTTPS](PERSONAL-MAIL.md#gmail-sending-over-https) with a send-only Google permission. **Delete** moves a synced Gmail message to Deleted Items in MailCraft and Trash in Gmail. Select several messages and confirm once to delete them together. Jev and category rescans only change your MailCraft folders.

[Privacy policy](PERSONAL-MAIL-PRIVACY.md)

## What we changed in MailCraft

We kept the Rust mail engine, command ribbon, reading pane and rule system. We added the Gmail connection, encrypted server cache and AI actions around those familiar controls.

- **A browser client with a small Go server.** MailCraft runs as WebAssembly. Go handles Gmail connections, storage and model traffic. Provider keys stay on the server.
- **A bounded inbox.** The browser loads up to 200 Inbox positions per page and fetches bodies on demand. Go gradually fills an encrypted SQLite cache and manages a separate 1 GB attachment cache. Search covers the loaded mail.
- **The same setup on another computer.** Sign in to the same server and your last saved theme, layout, Summary toggle, junk settings, categories and Jev refinements follow you. Wait for **Encrypted · Saved** before switching devices.
- **Lock the tab.** On a password-protected server, click the padlock when you step away. The server ends access after 15 minutes of inactivity or eight hours from sign-in. [How locking works](PERSONAL-MAIL.md#locking-the-screen)
- **Live updates.** Go checks Gmail about every five minutes, or sooner with **Sync Inbox**, and pushes changes to the open app over a WebSocket. Go can keep syncing with the browser closed. Jev catches up when you return.
- **Stay awake.** On a private device, click the sun beside the web app's padlock to keep the visible inbox unlocked for up to eight hours from sign-in. **Tab only** means the screen may still sleep. MailCraft checks for missed messages when the tab returns or the connection recovers.
- **Background filing.** Up to ten Jev requests run concurrently. Each has a 30-second timeout. Failed incoming jobs retry after 3, 9, 27 seconds and so on, up to a 15-minute interval. The encrypted queue survives a reload.
- **One activity indicator per message.** Hover the spinner beside a sender to see which jobs are running, even when filtering and summarizing overlap. A quiet footer notice flags exhausted AI credits.

### Security and privacy controls

Open **/security** on a password-protected HTTPS installation to manage optional safeguards.

- Add **passkeys** for sign-in with Windows Hello, Face ID, a fingerprint or a security key. Or enable **authenticator-app two-step verification** for password sign-in. One-use recovery codes help if the authenticator is unavailable.
- Review active sessions on other devices and revoke a session you no longer recognize. The page also shows recent security events with coarse device labels. Audit entries omit names, email addresses, network addresses, raw browser strings and session tokens.
- Connect Google Drive for **daily encrypted database backups**. Personal Mail verifies each upload and retains the newest three verified copies for that installation. You still need a separate safe copy of the mail encryption key to restore a backup.
- Turn on **extra encryption for mailbox and preferences in browser-to-relay sync**. This protects those sync payloads beyond HTTPS. The relay can still read the data. Sign-in, attachment transfers, Gmail downloads and AI requests continue to rely on HTTPS.
- Operators can configure **sealed startup mode** so the relay waits for the owner to unlock an encrypted vault before opening the mail store and provider credentials. It requires HTTPS and an owner password. This adds a startup lock. The running relay can still read mail.

AI sharing also gets a local minimization pass. Common email addresses, links, long numeric strings and recognizable credential patterns are masked before selected excerpts are sent. The matching is best effort. Review the preview and redact more when needed. This does not promise that all personal information is removed.

**Current limits** · One owner, one editing tab at a time. Gmail holds the original Inbox messages. Read, starred and answered flags can sync back. Your custom folders, rules, drafts and summaries live in the encrypted store. [Read the storage and recovery guide](PERSONAL-MAIL.md#storage-and-recovery).

## What leaves the server

Leave provider keys unset to use the client without AI. To enable a feature, set its server-side key in the private `.env` file following [the example](.env.example) and recreate the container. Model calls can use paid API credits.

| Feature | Recipient and input |
| --- | --- |
| Category suggestions | Runs in the browser on loaded mail. No provider request. |
| Neural Mail Filter | TypeSafe Jev gets category guidance, sender domain and role, subject and up to 2,400 characters of visible text. Common addresses and links are masked locally. Set `TYPESAFE_API_KEY`. |
| Optional second opinion | OpenAI Luna gets the sender domain and role, subject and minimized excerpt for borderline junk. Set `OPENAI_API_KEY`. |
| Summaries, rewrites and reply drafts | By default, OpenAI Luna gets the minimized subject and up to 4,800 characters per visible list item in **Summary** mode, or the text submitted through the assistant. Assistant text can be reviewed and redacted first. Set `OPENAI_API_KEY`. |
| Smart tools | On-demand reviews send bounded context from loaded items or messages you select to the configured model after local masking. The preview shows what will be shared. Outputs cite source messages for review. |
| Identity Scanner | OpenAI Luna receives a professional display name, business domain, topic and address-comparison flags for eligible first contacts. It does not receive the full email address, message body or subject for this lookup. Set `OPENAI_API_KEY`. |
| Learned Filing | The relay stores the approved match and message identifiers in an encrypted document. Matching uses headers and local categories. It sends no training examples to Jev. |
| Learned Important | The configured assistant receives one masked excerpt from the message you marked or unmarked, that choice and any optional reason. It does not receive other messages for this rule. Future messages are checked locally. |

Attachments stay out of model requests. Local masking is best effort and cannot promise that all personal details or secrets are removed. The relay encrypts cached message data with AES-256-GCM before writing to SQLite. A running server can read it, and some metadata remains visible on disk. Protect the host, browser session and backups.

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

For your own mail, open [Personal Mail](http://127.0.0.1:8772/), choose **Connect Gmail**, enter your primary address and a [Google app password](https://myaccount.google.com/apppasswords), then choose **Sync Inbox**. On a password-protected relay, Go encrypts your verified app password and resumes syncing after a restart. When using Gmail API sending or receive-only mode, sign in to MailCraft on another device to use that connection. Choose **Security → Forget Gmail sign-in** to disconnect. Unprotected local previews keep the password in memory only. The status bar shows the running version.

**On subsequent starts**, run `docker compose up -d`. Back up the data volume and its key separately. Replacing the key makes the existing database unreadable.

## Deploy on your own host

1. Check outbound access to Gmail IMAP on port 993 and SMTP on 465. If the host blocks SMTP, set `MAIL_RECEIVE_ONLY=1` in `.env` before starting the service. This disables SMTP. Until you authorize Gmail HTTPS sending, messages remain in Outbox.
2. Set `MAIL_ORIGIN` to your exact HTTPS origin. For Linux, use [a mounted password verifier and SSH recovery](PERSONAL-MAIL.md#recovering-a-forgotten-owner-password). Alternatively set `RELAY_PASSWORD` to a unique random value of at least 24 characters.
3. Keep port 8772 on loopback. Put a reverse proxy in front of it, preserve the Host header and support WebSocket upgrades. Follow the [HTTPS and storage guide](PERSONAL-MAIL.md#private-https-site) before making it reachable.
4. Build from source or pull a versioned GitHub Container Registry image such as `ghcr.io/monstercameron/mailcraft-plus-plus:0.12.1`. Verify the image digest before deploying.
5. For Android, [build and sign the companion app](https://github.com/monstercameron/mailcraft-plus-plus-mobile/blob/main/docs/distribution.md) for that same HTTPS origin. Mount the signed APK to offer it on both lock screens. The package is public and the mailbox still requires sign-in.

## Build on it

Run the focused tests with synthetic messages. See the [operator guide](PERSONAL-MAIL.md) for the full build instructions and [agent guide](AGENTS.md) for release rules.

```sh
(cd relay && go test ./... && go vet ./...)
cargo test --locked -p mailcraft-web --test live_inbox --test incoming --test message_activity --test neural_filter --test spam_filter
```

Please use invented messages and example domains in issues and tests. Keep real mail, keys, login details, logs and personal screenshots out of the repository.

## Credits and licensing

Personal Mail is an independent fork of [MailCraft v0.18.0](https://github.com/UCSLabs/mailcraft/releases/tag/v0.18.0). The MailCraft contributors built the Rust engine, formats, command system and interface. This fork adds the Gmail relay, encrypted cache, browser sync, assisted filing, summaries, rewriting and container deployment. UCS Labs does not sponsor or endorse this fork.

The upstream code is available under [MIT](LICENSE-MIT) or [Apache 2.0](LICENSE-APACHE). The Go relay uses MIT. See [NOTICE](NOTICE), [asset credits](ATTRIBUTION.md) and [trademarks](TRADEMARKS.md). The fork's [version](VERSION) is independent of upstream Cargo package versions.
