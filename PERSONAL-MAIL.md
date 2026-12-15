# Personal Mail

Personal Mail is a single-user fork of [MailCraft v0.18.0](https://github.com/UCSLabs/mailcraft/releases/tag/v0.18.0). It is independent of the upstream project. Keep this build on a private host.

## Open the app

The Windows preview uses [127.0.0.1:8772](http://127.0.0.1:8772/). The [sample mailbox](http://127.0.0.1:8772/?sample) is disposable. Changes in sample mode do not sync to your personal mailbox.

1. Click **Connect Gmail** and enter your primary Gmail address. On a custom Workspace domain, choose manual setup under **Advanced options**, then Google.
2. Use a [Google app password](https://myaccount.google.com/apppasswords) in the browser. This needs 2-Step Verification and an account that allows app passwords. Leave the Gmail IMAP and SMTP hosts at their defaults. Never put a password in a URL, the source tree, an AI prompt or a chat. Google OAuth is available separately for sending.
3. **Sync Inbox** starts the Go worker. With owner sign-in enabled, Go stores the verified app password in a separate AES-GCM encrypted SQLite record bound to this relay origin and Gmail host. Go reconnects after a restart, or after the first owner unlock for a sealed vault. Use **Security → Forget Gmail sign-in** to stop sync and remove the credential. Cached mail and Gmail API sending consent are separate. An unprotected loopback preview keeps the password in memory only. The server must be private and trusted.
4. Choose **Preview** above the message list for the original words or **Summary** for up to two lines per message. Preview is the default. It may load missing excerpts from Gmail via Go. Summary sends the subject and up to 4,800 characters of visible text to GPT-6 Luna through Go, with two requests at a time for visible rows. Newly visible mail can use API credits. Generated previews are cached with the message in encrypted SQLite. A saved summary remains at the top of the reading pane under **Summary**, even when the list returns to Preview. A manual summary replaces the short one. It stays out of replies and forwards. A small spinner on each row shows active work. Hover to see every task in progress, including Jev filtering, Luna review and summary generation.
5. Select a downloaded message for **Home > Assistant** or the reading pane's **Summarize** and **Rewrite** actions. You can redact the proposed text first. The assistant accepts up to 12,000 characters and excludes attachments.
6. In a draft, highlight a passage and right-click **Rewrite** to choose **Polish**, **Shorten**, **Professional** or **Friendly**. Review the passage and click **Rewrite**. **Apply** inserts the suggestion as plain text. Ctrl+Z undoes it. Nothing is sent automatically. The toolbar button can work on the entire editable draft. Check the preview for pasted quotes or signatures that lack markers.
7. A small **AI quota · Top up** link appears in the footer on an API billing error when there is room. Dismiss it for this session or open the billing page. A successful request clears the warning. The [API and ChatGPT have separate billing](https://help.openai.com/en/articles/9039756-managing-billing-for-chatgpt-and-the-api-platform).

## Gmail sending over HTTPS

For one owner on a password-protected HTTPS origin, enable the Gmail API, configure Google Auth Platform and create a Web application OAuth client. Register only the exact redirect URI `https://your-mail-host/gmail/callback`. In testing mode, add the owner as a test user. Keep client credentials in private runtime configuration outside Git. Set `GMAIL_CLIENT_ID`, `GMAIL_CLIENT_SECRET` and `GMAIL_SENDER` to the web client settings and the connected Gmail address. Set `MAIL_RECEIVE_ONLY=1` to block SMTP. Keep request query strings out of proxy logs.

Review Outbox before enabling delivery. Unlock the site, open `/gmail/connect` on the same origin, and authorize Google’s email identity and Gmail send permission. Reload the app and use **Reply** or **New Email**. The server stores the refresh token encrypted. If Google expires the grant, reconnect on the same page. If a send has an uncertain result, check Gmail Sent before trying again. [Privacy and revocation](PERSONAL-MAIL-PRIVACY.md)

**Delete** moves a synced message to Deleted Items and then to Gmail Trash, even if you already filed it in MailCraft. A single message moves immediately. Multiple messages need one confirmation. Work online in the active tab. If Gmail doesn’t confirm, MailCraft tries to return the message to its previous folder. Sync Inbox to check the result. To restore the Gmail copy, move it out of Gmail Trash before Gmail empties it. Local drafts and automatic filing stay in MailCraft.

### Gmail connection checks

- **Connect** activates after all 16 app-password characters are present. Google’s groups can be separated by spaces. Use a password generated for the same Google address. Pressing Enter with an incomplete value makes no network request.
- **IMAP sign-in rejected** means the connection reached the authentication step. Check the account and app password. **SMTP sign-in rejected** refers to the outgoing connection. The setup checks both before saving the account.
- **Mail connection interrupted** means the tunnel closed. Check that the relay is still running, that the page was opened at its exact configured origin and that it can reach imap.gmail.com on 993 and smtp.gmail.com on 465. If the server just restarted, reload the page to obtain a fresh browser session.
- After connecting, **Sync Inbox** replaces **Connect Gmail**. SQLite sync has its own indicator. An empty cache with **Encrypted · Saved** does not establish a Gmail connection.

### Current limits

- **All Mail** combines messages from the synced Gmail Inbox, including those now in private folders and local Archive. It excludes drafts, Junk and deleted messages. Each message appears once, newest first, with no priority or reminder promotion. The relay continues to mirror Inbox only. Other Gmail folders, including older archived and sent mail outside that mirror, are not imported.
- **Unread** uses the whole synced Inbox, even when the only unread message is months old. Each list has its own pages. Pull down at the top of a list on a touchscreen, or use **Sync Inbox** on the web and **Refresh** on Android. Android v0.16.0 or later follows saved mailbox changes and new scans on the first page. Later pages keep your place until you refresh.
- Use the page arrows at the bottom of the Inbox list to change pages. Go returns windows of up to 200 positions per list, plus local folders, drafts and pending moves. Changing pages reloads the app and releases the previous page. Wait for saves before switching. Search, counts and mailbox exports in the browser cover the loaded subset. Use a server backup for a complete copy.
- Go reads the Inbox in read-only mode, saves headers first and collects full messages gradually. It checks stored UIDs before downloading. Opening a message can fetch it sooner. MailCraft can push read, starred and answered flags. Private filing stays local. Confirming Delete moves the selected message to Gmail Trash.
- The background worker skips individual messages above 32 MiB. Browser downloads and SMTP messages are limited to 8 MiB each. The browser can release older fetched bodies once it reaches eight ordinary messages or 8 MiB of loaded content. Selected mail, drafts, imports, protected originals and local edits may need additional memory. WebAssembly can reuse freed memory without returning it to the operating system.
- Sending mail, running rules and using AI require the browser to be open. A disconnected tab holds unsaved edits only in memory. Keep the tab open and retry until storage confirms the update.
- This is a private, single-owner build. Choose one browser tab for editing. The browser does not merge conflicting saves. This build has no multi-user isolation.

## Reading tools

Hover for 500 ms over a message to see its saved summary. A spinner means generation is already under way. Hovering on its own never sends an email to a model. Turn the popover off under **File → Options → Mail → Show full summaries when hovering over messages**. This preference follows you to another device. Use **Copy summary** or collapse the summary in the reading pane. Search the loaded mail with `has:summary` and `-has:summary`. These searches pause automatic previews and generation.

**Which sites?** lists up to ten hosts for blocked pictures without loading the pictures. A different Reply-To domain gets a visible warning. A verification code’s approximate age comes from the message timestamp and says nothing about whether the code has expired. A proposed appointment checks for time conflicts in visible local calendars. Search and sort server attachments by name or size before downloading.

Use **Hide email addresses** in the assistant to replace common address patterns in the editable preview. Review the whole preview before submitting it. Choosing **Undo** immediately restores the previous preview. In a draft rewrite, choose **Show changes** to see what the suggested edit adds or removes.

**Identity Scanner** is off by default. Enable automatic incoming filtering and junk screening under **Home > Neural Mail Filter**, then choose **Identity Scanner**. Only incoming business, hiring, payment or access requests with a matching subject qualify after a low junk score or a legitimate second opinion. It skips known senders in the complete synced Inbox, common automated and personal addresses, protected messages and exclusions. It cannot see mail that has already left the synced Inbox. One lookup runs at a time. The Go relay sends Luna High a display name, business domain, topic and address comparison flags. This lookup omits full email addresses, bodies and subjects. Public web searches can use credits. Reviews require a completed search with citations and stay in encrypted storage. Public sources can be incomplete or misleading and cannot authenticate a sender.

Open a message to look for upcoming dates and clearly labeled verification codes or product keys. Both checks run locally. **Copy** puts the complete value on the system clipboard, where clipboard history can retain it. The automatic AI paths skip excerpts with recognized credential patterns. Detection is heuristic, so use **Never scan** for sensitive correspondence.

**Add to calendar** opens an appointment for review. Check the date and time zone before saving. A detected future day is remembered even if you skip the appointment. A **Reminder** row promotes the message in Inbox on the preceding day and the event day. Dismissing restores normal order without changing Gmail. Each day has its own dismissal. Older messages can accompany page one, with up to 32 extra reminder candidates. Reopen page one after a date change to refresh off-page candidates.

## Neural Mail Filter

**Never scan** applies to exact, case-insensitive addresses in From, Reply-To, To, Cc and Bcc when available. Use **Use sender** to fill in the selected address and press **Add**. It skips automatic filtering, the model assistant, related draft rewrites, category suggestions and the two local detectors. To cover alternate sender aliases, add each one. Previous calls cannot be recalled. Regular Gmail sync, message rendering and search still work. A browser with stale preference revisions must reload before making new provider requests.

Open **Home → Rules → Neural Mail Filter** or use **Home > Neural Mail Filter**. Start with the eight suggested local category and folder pairs or add your own. Under **Manage Rules**, enable a local rule with one category condition and one move action. Its name describes the topic. Rules with exceptions, extra actions, account changes or unsafe destinations are excluded. A category can also be used via an existing custom folder.

Use **+ New category** to supply a name and optional destination. **Matching folder** creates a local folder with the category name or reuses an existing one. Choose **Edit** next to a category to refine its scope. In **What belongs here**, describe its purpose. Use **Include** and **Exclude** for positive and negative examples, each up to 240 characters. For Travel, include confirmed flights and hotel bookings and exclude airfare sales. Jev receives this guidance with future classification requests, so use general examples. It affects future scores without retraining the model. Category refinements stay alongside MailCraft’s encrypted mailbox. To return to the original rule description, clear all three fields and save. Change rule order and destinations under **Manage Rules**.

**Filter older Gmail** defaults to seven days. Review the count and the credit warning, then start the scan. The date range stays fixed while processing. Keep the editing tab open. The relay can supply cached messages with Gmail paused, but reconnect to fetch missing bodies. The job saves progress, shares up to ten Jev requests with other filtering, and can be paused and resumed. Only **Resync All** includes both the full mirrored Inbox and previously filed messages in local custom folders and Archive. This is a separate, potentially expensive action.

Use **File similar** on an Inbox message to preview a correction. Choose one message, a linked thread, a sender or a sender and subject phrase. **Find missed mail** under Neural Mail Filter starts from a category. Review up to five examples and the total before approving up to 500 messages. Learned Filing keeps up to 128 future matches. It protects manual decisions during rechecks. Turn on automatic filtering in the web editing tab to process new arrivals.

Changing guidance and examples affects future classifications. Structural changes such as removing a category or changing the destination put affected messages into a recheck queue. Another edit or addition restarts a 60-second grace period, which gives you time to recreate a rule. A recheck can return previously managed mail to Inbox if it no longer matches. Unrelated labels are preserved. Use **Pause recheck** to defer the work. Nothing in this filter changes Gmail labels or deletes mail.

Choose **Filter newest 20** on the first Inbox page for a single batch, or select Inbox mail and choose **Filter selected**. The dialog tracks checked and filed messages, plus second opinions from Luna. Its category totals include read and unread mail in local folders and on the loaded page. A message can count toward several categories and just one destination folder. The sidebar shows totals for local custom folders. The Gmail download indicator and Jev activity are separate. MailCraft sends the sender, subject and up to 2,400 characters of visible text to Jev via Go. No attachments are sent. MailCraft uses an independent yes/no score for each saved category. It applies every category scoring at least 75% and files using the first matching rule in MailCraft order. Uncertain mail stays in Inbox.

**Automatically filter incoming mail on every page** starts from the current Inbox position and skips historical mail. Jev runs while MailCraft is open and catches up on the next visit. Go keeps downloading headers and bodies while the tab is closed, as long as Gmail remains connected. Filtering can overlap across arrivals. A spinner beside the sender shows an active job. MailCraft and Go each cap Jev at ten simultaneous calls. Each provider call times out after 30 seconds. Failed incoming jobs retry indefinitely after 3, 9, 27, 81, 243 and 729 seconds, then every 15 minutes. The queue is encrypted with the mailbox. Waiting retries free up slots. Stopping the automatic filter clears its pending work.

**Move likely spam to Junk E-mail** applies a 98% threshold before category rules. It skips contacts, safe senders, the account owner and marked or previously handled messages. Use **Junk > Not Junk** to correct a decision. Protected messages are skipped before model submission. Check category assignments periodically.

**Ask Luna to review borderline junk** adds an optional second opinion. Jev scores of 80% through just under 98% send the same sender, subject and text excerpt to GPT-6 Luna via the Go relay. The second opinion can consume OpenAI API credits. No attachments, Jev scores or rules are submitted. At most two reviews run at once. A clear junk verdict uses MailCraft’s local Junk action. A legitimate verdict resumes normal category filing. Uncertain, invalid or failed reviews leave the message in Inbox. Lower scores follow ordinary filing. Scores at or above 98% keep the direct Jev decision. The review route requires the configured OpenAI Luna model and refuses alternative endpoints. Disable the review checkbox at any time to return to Jev alone.

**Suggest categories** scans loaded mail in the current account, including local folders and the current Inbox page. It uses subjects, cached excerpts and available message text. It makes no storage or model requests of its own. It ranks a built-in English topic list by recurring matches, skips names and aliases already present, and requires at least two matching messages. Expand examples, select useful topics, and edit the names and descriptions in **Review**. **Add rules** creates matching local folders and saved MailCraft category rules that Jev uses on subsequent runs. Original messages stay in place.

**Android message controls** require v0.20.0 or later on the phone and relay. Connect Gmail sending on the web before composing. Use the pencil to write a new message. Reply uses Reply-To when present. Reply all also includes the other visible recipients. Check To and Cc before tapping Send. Replies and forwards use plain text and omit files and images. If Gmail does not confirm delivery, check Sent before trying again.

The star sets MailCraft importance. The envelope changes the Gmail read flag. Confirming Delete moves one message to Gmail Trash and removes it from the live list. Copies explicitly saved on the phone remain separate.

Android access tokens issued to enrolled phones last up to seven days. A new signed device proof rotates the token within the original 30-day registration. Locking, revocation and sign-out can end access earlier. With a mounted password verifier and an unsealed startup, the encrypted .reader-keys file beside the database retains device public keys across restarts. The phone must sign a fresh challenge. Bearer tokens stay in memory. Changing the verifier invalidates those registrations. Other setups require sign-in after a restart. A legacy reader login without a phone key still expires after 15 minutes. Notifications use a separate permission.

## Testing importance rules

Right-click **Important** and select **Test on loaded mail**. This checks one rule in isolation against up to 40 other eligible messages from the same account and sender, spread across the dates currently loaded. It skips the teaching example. The match count measures coverage of this sample, not accuracy. A disagreement means a matching message has a manual decision opposite to the rule. Testing changes nothing and never downloads mail. Editing a reason pauses the countdown. Starting another mark before the timer expires leaves the earlier mark on that message only.

The Docker reader can estimate importance for new Gmail headers while the web app is closed. It runs the same local Rust topic matcher on the subject and saved rules for the exact sender. No provider request or mailbox write is made. This provisional view has no body context or Jev verdict. The web app handles full filtering when it returns. Saved decisions take priority. The local Go-only preview shows saved marks. The Android notification grant still sees only an opaque arrival cursor.

## Locking the screen

On a password-protected server, enter the **Owner password** to open your mail. Use the padlock in the quick access toolbar to lock this browser without closing the tab. Tabs in the same browser profile share the cookie. Separately signed-in devices keep their own sessions. Go revokes the locked session, cancels its active tunnels and expires the cookie. Gmail background sync can continue on the server.

By default the server locks sessions after 15 minutes without user activity or eight hours from sign-in. Background sync does not count as activity. After five failed sign-in attempts the single-owner login pauses for the remainder of a one-minute window. The browser uses a server-rendered password form and a fresh session cookie. It no longer uses browser-cached HTTP Basic credentials.

On a private device, choose **Stay awake** beside the padlock to keep the visible inbox unlocked until the eight-hour limit. The tab requests a screen wake lock, which can use more battery. **Tab only** means the browser may let the screen sleep. Hiding the tab pauses renewal and covers the mailbox. On return, MailCraft verifies your session and checks for missed updates. Tabs sharing the same browser session share its idle deadline. Click the sun again to turn this off. Locking or reloading also clears the choice.

A clean lock replaces the WebAssembly page with the sign-in page. If unsaved edits are present the browser shields the editor and requires authentication before resuming. Pending work can remain in browser memory. Do not reload a locked tab containing unsaved work. If the network is down, the cover can hide the app immediately but the server cannot receive a lock request until connectivity returns or the session expires. Use your operating system lock as well on a shared machine. MailCraft disables the application console logger. Browser developer tools may still show network activity and retain previous requests.

On Windows, launch with ./Start-PersonalMail.ps1 -PasswordLock to choose the owner password in a masked prompt for that run. The default local development mode without RELAY_PASSWORD is for trusted loopback use only and has no password lock. Docker deployments on HTTPS require a separate strong owner password.

### Recovering a forgotten owner password

Linux deployments can use a mounted password verifier. On a new host, run these commands from the repository and leave `RELAY_PASSWORD` empty. Use the same Compose files for future updates. The project name is `personal-mail`. When migrating an existing installation, preserve its original project name and data volume.

```sh
sudo python3 deploy/owner-password.py --init
docker compose -f compose.yaml -f deploy/owner.compose.yaml up --build -d
```

The tool prompts twice without echoing input. It writes only a random salt and a PBKDF2-HMAC-SHA256 verifier with 600,000 iterations in `/etc/personal-mail/auth/owner.hash`. The relay reads that directory through a read-only mount. Choose a unique password of at least 15 characters. Prefer a longer random password from a password manager.

If you forget it, sign in to the host using your existing administrative SSH access and run the following command from the checkout.

```sh
sudo python3 deploy/owner-password.py --reset
```

The reset stops the running Personal Mail service, replaces the verifier and starts the service again. It invalidates previous sessions. Reconnect Gmail after signing back in. It cannot retrieve the old password, recover a lost database encryption key or recover unsaved edits. No reset endpoint is exposed to the web. For environments using `RELAY_PASSWORD` directly, replace that secret and recreate the service instead.

## Switching devices

Sign in to the same Go server from the other browser. Go stores your appearance, ribbon, reading pane, sorting, list preview mode, neural filtering and junk review toggles in encrypted preferences. Categories, guidance, folders, rules, saved drafts, pending jobs and generated summaries use the encrypted mailbox. A new server with an empty volume has its own state.

Use one editor at a time. Wait for **Encrypted · Saved** before leaving. Already-open sessions do not merge edits. A stale save is rejected. If you see **Sync conflict**, preserve any unsaved edits before reopening the app. Temporary searches, the open message and the current page are specific to a visit. On a protected receive-only or Gmail API relay, a new browser uses the saved connection without receiving the app password. Direct browser SMTP configurations still need a session sign-in for SMTP. A rejected credential requires a new app password. Temporary connectivity failures leave the saved sign-in intact.

## Gmail and the local cache

Gmail is authoritative for Inbox membership and flags. Go scans Gmail over IMAP about every five minutes and **Sync Inbox** requests an earlier scan. Go pushes progress and the latest completed scan revision to the open browser over a same-origin authenticated WebSocket at `/tunnel/events`. MailCraft checks for changes on connection, reconnection and new revisions. If WebSocket upgrades fail, the client retries the socket and falls back to HTTP status checks every 30 seconds. There is no routine status or arrival polling while connected. Mail downloads and comparisons remain bounded HTTP requests. The open app compares loaded Inbox rows to that scan, including when total counts are unchanged. Local unsynced edits, drafts and filing decisions are preserved. A partial page never establishes a removal. A change of Gmail UID validity pauses reconciliation to prevent messages from being matched to reused identifiers. The cache needs a deliberate rebind if that happens. MailCraft does not create Gmail filters or labels, archive Gmail messages, or send deletion commands when Jev files mail.

Gmail can repopulate received messages. Custom views, rules, summaries, drafts and pending actions live in the encrypted store. Keep a backup of that state. The service blocks new retrieval of stale Gmail content after a complete scan. Old encrypted records can still occupy disk space.

Choose **Server attachments** in the reading pane to cache the message's attachments on demand. Files download through an authenticated browser download without loading the whole file into WebAssembly. The attachment quota is 1 GB (1,000,000,000 decoded bytes) in addition to the raw Gmail mirror and SQLite overhead. The server uses encrypted 128 KiB chunks. If a set of attachments would exceed the quota, the server declines to cache it and leaves existing files in place. The 32 MiB total source-message limit and the 8 MiB ordinary browser message limit still apply. Use Gmail directly for larger messages.

## Deployment with Docker Compose

Build from this checkout. The earlier preview image predates encryption and must not be used with an upgraded database. Set MAIL_KEY_PATH to a private 64-character hex key file on the host, outside the repository and the data volume. Generate it once with a secure random generator such as openssl rand -hex 32. Restrict read access to the owner and container UID 65532. Back up the key separately and reuse it for every restart.

Use Docker Engine with Compose on Linux containers. The build targets Linux ARM64 or x86-64 on a matching build host. Only ARM64 was run during development. Run commands from the repository root. The local Windows preview and Compose both default to host port 8772. Stop the preview before using the same port. Launching a container on a different machine creates a separate data store.

```sh
docker compose config --quiet
docker compose up --build -d
docker compose logs mail
```

The service listens on host loopback only. Check [the health endpoint](http://127.0.0.1:8772/health) for HTTP 204. The container runs without root or extra capabilities. Its root is read-only. The writable named volume `personal-mail-data` holds `/data/inbox.sqlite` and its WAL files. Recreate containers freely with that volume attached. Removing the volume erases that deployment's data.

For hosts that block outbound SMTP, set `MAIL_RECEIVE_ONLY=1` before starting the container. This refuses SMTP. Without a connected Gmail API client, setup checks IMAP alone and shows **Receive only**. Messages queued in Outbox could send if you later enable sending. Review the Outbox before changing this setting.

### Private HTTPS site

Serve the app at the root of a dedicated HTTPS hostname. Keep the port private. Configure your trusted reverse proxy to preserve the public Host header, support WebSocket upgrades, allow uploads up to 65 MiB, and disable response buffering for the streaming LLM route. Route all requests to the same instance. Use only a trusted private computer for the loopback default, which has no password challenge.

Copy `.env.example` to an untracked `.env` beside `compose.yaml`. Set `MAIL_ORIGIN` to the exact public origin, such as `https://mail.example.org` without a trailing slash, and set `RELAY_PASSWORD` to a strong random password of at least 24 characters. Enter the owner password in the sign-in form. The relay refuses a non-loopback origin without HTTPS and a password. Do not expose the default loopback configuration publicly or rewrite the incoming Host to fake loopback. Use a persistent private browser profile.

### Optional AI settings

Set these values on the server, then recreate the container. For the native preview set them as process environment variables when starting the relay. The Windows launcher can read the Jev key and OPENAI_API_KEY from Desktop/shared/api keys.md when no explicit provider key is present. Keep that file private.

| Variable | Value |
| --- | --- |
| `TYPESAFE_API_KEY` | A [TypeSafe](https://api.typesafe.ai/docs) key for Jev |
| `OPENAI_API_KEY` | OpenAI API credential for the Responses API |
| `OPENAI_MODEL` | Defaults to `gpt-6-luna` |
| `LLM_MODEL` | Model name for an explicitly configured alternative endpoint |
| `LLM_ENDPOINT` | Full OpenAI-compatible chat completions endpoint, including the path |
| `LLM_API_KEY` | Bearer key when the endpoint requires one |

MailCraft builds prompts and validates typed Jev answers. The Go relay controls provider URLs, models and keys, strips site credentials and refuses redirects. It requests text-only OpenAI responses with storage disabled. Review [OpenAI data controls](https://developers.openai.com/api/docs/guides/your-data) and [TypeSafe retention settings](https://help.typesafe.ai/articles/5974925716). Selected mail goes to the chosen provider. A custom LLM endpoint takes precedence over OpenAI. A loopback URL inside Docker refers to the container itself.

## Watching Gmail sync

The spinner beside the Gmail count and the animated **Sync Inbox** icon on the simplified Home ribbon reflect the current sync. A connected relay reports its phase over the authenticated WebSocket. The count shows indexed headers during the scan, then downloaded message bodies. Items too large to download stay in Gmail. **Encrypted · Saved** refers to the Go store and is independent of Gmail progress. When you see **Gmail paused**, choose **Sync Inbox** to reconnect.

For a Linux deployment using Docker's journald driver with the tag `personal-mail`, run `journalctl -t personal-mail -f`. With the default Docker logging driver, use `docker compose logs --tail 50 --follow mail`. Look for `sync_scan_complete`, `sync_downloading`, `sync_up_to_date` and `sync_failed`. The relay limits repeated progress logs to one every 30 seconds per phase. Sync records contain counts, phase transitions, failure categories and retry intervals. They omit mail, credentials and account identifiers.

## Security and backups

Open the settings icon beside Lock or visit `/security` on your origin. Passkeys and authenticator codes are optional. Set up an authenticator, verify its first code, then keep the one-use recovery codes offline. Registration, removal and recovery changes require fresh verification. Review the session list and revoke devices individually. The activity history keeps 64 events. A disconnected browser may retain displayed mail until its next check. A compromised browser or a server administrator can still read an open mailbox.

Extra sync encryption protects the contents of mailbox and preference requests within HTTPS. It uses a fresh P-256 exchange and separate directional AES-GCM keys. Sign-in, attachment data, other API calls and the application code still rely on TLS. A proxy able to replace the client or the key exchange remains trusted. Turn the feature off before locking and signing in again to return to ordinary sync.

Enable the Google Drive API for your existing OAuth client project, then use **Connect Google Drive** in Security. It uses the same registered callback as Gmail sending, with a separate limited Drive grant. The first upload runs automatically and retries failures after an hour. Allow space for two extra database copies during each run. Verify the most recent backup timestamp. Keep a separate secure copy of the 32-byte mail key as 64 hex characters.

Verify a downloaded backup before restoring it. Run these commands with the relay binary offline on a trusted machine. Use a new output path.

```sh
relay restore-backup -in snapshot.mcb1 -key-file mail.key -verify-only
relay restore-backup -in snapshot.mcb1 -key-file mail.key -out recovered.sqlite
```

Start an isolated relay with the original key and recovered database. Confirm the account, drafts, and rules. A restored database also restores past sign-in factors and authorizations. Refresh recovery codes and check registered passkeys before reopening access. Review the Outbox and older grants before reconnecting Gmail. Keep the original database and sidecars until recovery is verified.

### Optional password-wrapped storage

On an HTTPS installation with an owner verifier, use Python with the cryptography package on a trusted offline machine. Supply provider keys through its protected environment. The supported names are OPENAI_API_KEY, TYPESAFE_API_KEY, LLM_API_KEY and GMAIL_CLIENT_SECRET. Run `python3 deploy/seal-vault.py --key mail.key --verifier owner.hash --out vault.json`. Keep an encrypted recovery copy of all three inputs outside the server. In a separate test installation, mount the vault as /run/owner/vault.json and set MAIL_VAULT_FILE to that path. Remove the plain key mount and MAIL_KEY_FILE, raw provider secrets and GMAIL_REFRESH_TOKEN from that installation. Keep client IDs, model names and GMAIL_SENDER as normal settings. Verify the first password login, MFA, provider access and a restore before migrating. The first password unlock after restart is required before passkeys, mail or backups work.

For a forgotten password in sealed mode, create a fresh verifier in a clean installation with the recovery key and provider credentials. Rewrap the same key against that verifier, test the pair offline and deploy both together. Resetting only the verifier would lock out the database. Recovery codes replace only the second factor.

## Storage and recovery

Go encrypts the mailbox, preferences, Gmail index and individual MIME records with AES-256-GCM before SQLite writes. SQLite structure, revision hashes, record sizes, opaque account identifiers, UIDs and timestamps remain visible. The local browser reads mail into memory using no-store requests. Old synced Cache Storage entries are retired after confirming the server copy. This does not erase historical backups, browser recovery files or operating system swap. Protect the host and browser profile. An authorized session on a running server can read mail.

On Windows the default random encryption key is in the current user's Credential Manager, identified by the absolute database path. Moving the file or changing users can prevent decryption. Protect the credential separately before any migration. Docker uses the mounted key file instead. A missing or wrong key cannot open an encrypted database. Stop the service and back up the data directory with its SQLite sidecars, or use the [SQLite backup API](https://sqlite.org/backup.html). Never share one database between two running relays.

The native mailbox document has a 64 MiB cap. Stored MIME records and the encrypted Gmail index are separate. Go merges page saves with off-page messages using revision checks. Wait for **Encrypted · Saved** before closing. A revision conflict requires preserving your edits before reloading.

## Developer checks

```sh
cd relay
go test ./...
go vet ./...
cd ..
cargo test --locked -p mailcraft-proto
cargo test --locked -p mailcraft-web --test neural_filter --test incoming --test message_activity --test spam_filter
rustc --edition 2024 --test apps/mailcraft-web/tests/revisions.rs -o target/revisions
rustc --edition 2024 --test apps/mailcraft-web/tests/google_password.rs -o target/password-tests
./target/revisions
./target/password-tests
```

The local Windows checkout includes a compiled preview in `dist/web`. Run `./Start-PersonalMail.ps1` from PowerShell if the preview is stopped. For a fresh build use Compose. A native Rust web build also needs Trunk 0.21.14, wasm-bindgen 0.2.129 and the wasm32-unknown-unknown target. The packaging step externalizes Trunk's initialization script because the relay disallows inline scripts. Trunk alone is insufficient. See the Dockerfile for the build commands.

For synthetic browser testing, run `MAIL_SANDBOX=1 go test -run TestBrowserSandbox -timeout 30m` inside `relay` on a POSIX shell after building the static site. Open port 8788 in a separate browser profile, choose a fictional address such as `tester@studio.example`, select Advanced options and Google manually, and use 16 fictional letters. This test fixture has no network connection to Gmail or AI providers. Stop it after testing.
