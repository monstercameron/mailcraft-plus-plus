# MailCraft++

**We wanted a decent mail client we could open anywhere.** One that remembers how we sort mail, shows the important part of a long thread before we open it, and lets us rewrite one awkward sentence without handing over the entire draft.

So we took the desktop-style reading pane, ribbon and rules from [MailCraft](https://github.com/UCSLabs/mailcraft) and brought them to a browser. The result is **Personal Mail**, a self-hosted client for one Gmail account. Run it on a machine you trust and open the same inbox from another computer.

[Try it locally](#try-it-locally) · [How filing works](#one-trip-three-messages) · [What leaves the server](#what-leaves-the-server) · [Deploy](#deploy-on-your-own-host) · [Operator guide](PERSONAL-MAIL.md)

> **Early release · [0.1.0](VERSION)** — Single owner, one editing tab at a time. Gmail remains the source of truth for the Inbox. Your folders, rules, drafts and summaries live in an encrypted server-side store. AI features are optional.

## One trip, three messages

Create a **Travel** category under **Home → Neural Mail Filter**. Include confirmed bookings and itinerary changes. Exclude fare sales. Add a **Receipts** category for proof of payment. Put Travel first in the rules list.

| Mail arrives | What the rules can do |
| --- | --- |
| “Flight confirmed · payment received” | Apply **Travel** and **Receipts**. The first matching rule files it under **Travel**. |
| “Your gate has changed” | Show a two-line summary in the list. Open the message to see **Summary** above the original email. |
| “Half-price flights this weekend” | Leave the promotion out of **Travel**. Refine the examples if the filter gets it wrong. |

That filing stays in Personal Mail. Jev never creates a Gmail label, archives a message or deletes mail. You can switch the list back to **Preview** and still see a saved summary when you open the message.

- **Find missing categories.** The suggestion wizard looks at the mail already loaded in memory. You choose which suggestions become rules.
- **Give uncertain junk a second look.** Optionally ask Luna to review Jev scores from 80% to below 98%. A failed or uncertain review leaves the message in the Inbox.
- **Edit only what you select.** Highlight part of a draft, right-click **Rewrite**, choose a style, then review the edit before applying it. Undo works as usual.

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

For your own mail, open [Personal Mail](http://127.0.0.1:8772/), choose **Connect Gmail**, enter your primary address and a [Google app password](https://support.google.com/accounts/answer/185833), then choose **Sync Inbox**. The app password stays in process memory. A server restart requires a new sign-in. The web build does not support Google OAuth yet.

**On subsequent starts**, run `docker compose up -d`. Back up the data volume and its key separately. Replacing the key makes the existing database unreadable.

## What runs where

| Component | Responsibility |
| --- | --- |
| [Browser · Rust and WebAssembly](apps/mailcraft-web/) | Displays up to 200 Inbox positions per page, loads message bodies on demand, evaluates rules and builds model requests. Search covers the loaded subset. |
| [Relay · Go](relay/) | Connects to Gmail, manages the encrypted SQLite cache and forwards model requests. Checks the Inbox about every five minutes and pushes changes over a WebSocket. **Sync Inbox** requests an earlier check. |
| Gmail | Holds the original Inbox messages. Read, starred and answered flags can sync back. Local categories and filing decisions stay in Personal Mail. |

The relay can keep collecting messages while the browser is closed. Automatic classification catches up when you reopen it. A separate 1 GB attachment cache lets you download files without loading them into WebAssembly. [See size limits, recovery and troubleshooting](PERSONAL-MAIL.md).

## What leaves the server

Leave provider keys unset to use the client without AI. To enable a feature, set its server-side key in the private `.env` file following [the example](.env.example) and recreate the container. Model calls can use paid API credits.

| Feature | Recipient and input |
| --- | --- |
| Category suggestions | Runs in the browser on loaded mail. No provider request. |
| Neural Mail Filter | TypeSafe Jev gets category guidance, sender, subject and up to 2,400 characters of visible text. Set `TYPESAFE_API_KEY`. |
| Optional second opinion | OpenAI Luna gets the sender, subject and same excerpt for borderline junk. Set `OPENAI_API_KEY`. |
| Summary and rewrite | By default, OpenAI Luna gets the subject and up to 4,800 characters per visible list item in **Summary** mode, or the text submitted through the assistant. Set `OPENAI_API_KEY`. |

Attachments stay out of model requests. The relay encrypts cached message data with AES-256-GCM before writing to SQLite. A running server can read it, and some metadata remains visible on disk. Protect the host, browser session and backups.

## Deploy on your own host

1. Check outbound access to Gmail IMAP on port 993 and SMTP on 465. If the host blocks SMTP, set `MAIL_RECEIVE_ONLY=1` in `.env` before starting the service. This skips the SMTP sign-in check, displays a receive-only status and rejects outgoing sends.
2. Set `MAIL_ORIGIN` to your exact HTTPS origin and `RELAY_PASSWORD` to a unique random value of at least 24 characters. Use the login name `owner`.
3. Keep port 8772 on loopback. Put a reverse proxy in front of it, preserve the Host header and support WebSocket upgrades. Follow the [HTTPS and storage guide](PERSONAL-MAIL.md#private-https-site) before making it reachable.
4. Use the source build above or, once published, a versioned GitHub Container Registry image. For release `v0.1.0` the image name is `ghcr.io/<owner>/mailcraft-plus-plus:0.1.0`. Replace `<owner>` with the lowercase GitHub owner and verify the image digest before deploying.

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
