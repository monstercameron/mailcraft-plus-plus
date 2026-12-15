# Personal Mail privacy policy

Personal Mail is a self-hosted mail client for a single owner. The person operating the server controls that copy of the app, its configuration and its data. The public source repository does not receive your mail.

## Google data

**Sending.** If you connect Google, Personal Mail requests your account identity and email address to check that you are the configured sender. The Gmail send permission lets the relay deliver messages and replies you submit, including recipients, attachments and quoted text, through Google. It does not grant access to read or delete your mailbox. The server encrypts its refresh token in SQLite. The browser does not receive it.

**Reading.** A separate Gmail app password lets the relay read the Inbox over IMAP, synchronize read, flagged and answered status, and move synced messages to Gmail Trash when you choose **Delete**. A single message moves immediately. MailCraft asks once for a multi-message selection. When owner sign-in is enabled, the relay saves the verified app password encrypted in SQLite. The relay needs its encryption key to reconnect to Gmail. Signed-in clients can use this connection without retrieving the password. An unprotected local preview keeps it only in memory. MailCraft’s filing rules and folders are local. The server keeps encrypted mail, attachments, summaries, translations, preferences, rules and drafts. A signed-in device can display decrypted content. Copies you download or place on the clipboard are controlled by that device.

**Optional Google Drive backups.** When you connect Drive separately, the app verifies the configured account and requests [access to files used by this app](https://developers.google.com/workspace/drive/api/guides/api-specific-auth) with the drive.file permission. It uploads encrypted SQLite snapshots, including encrypted mail, authentication state and settings. Filenames, sizes and times are visible to Google. After verification the app moves older backups from this installation to Drive Trash, keeping three. Stopping backups forgets the local token. Existing files remain in Drive. Google account settings let you revoke access.

## Sign-in and activity

The server stores passkey public credentials, authenticator secrets and recovery-code hashes inside encrypted SQLite records. A separate activity file keeps up to 64 events with times and coarse device labels. The browser keeps the extra sync encryption preference locally. Its temporary session keys stay in memory.

## Optional processing

When you enable automatic filtering, TypeSafe Jev receives the sender domain, role hint, minimized subject, category guidance and a limited excerpt. Enabling summaries sends visible message excerpts to the configured language model. You can also request translation, share selected text for rewriting, request a reply, or opt into a second junk review. Optional identity research can send professional contact details and a company domain to OpenAI for web searches. Smart tools submit only the displayed review context and tool instructions. Draft checks may include attachment types and counts. Importance feedback can include a masked excerpt and optional reason, with later matching done locally. Masking can miss sensitive facts. These features are separate from Google authorization. The [guide](PERSONAL-MAIL.md) describes their controls and exclusions. Providers process requests under the owner’s service agreements.

Personal Mail’s use and transfer of information received from Google APIs follows the [Google API Services User Data Policy](https://developers.google.com/terms/api-services-user-data-policy), including its Limited Use requirements. The software does not sell mailbox data, serve ads, train general-purpose models or grant developers access to your inbox.

## Retention and control

Use **Security → Forget Gmail sign-in** to stop the worker and remove the saved app password from the live relay. Previous encrypted backups can still contain it. Revoke sending permission through [Google Account connections](https://myaccount.google.com/connections) and revoke the app password separately under [App Passwords](https://myaccount.google.com/apppasswords). Revocation prevents future authorized use. It does not erase cached data. The operator retains the encrypted server volume and any backups until removed. To delete all stored data, the operator must remove the volume and backups, which also removes local-only folders, drafts, preferences and rules. Removing those files does not remove the originals from Gmail. Gmail controls its own Trash retention.

For access, corrections or deletion, contact the operator of your installation using the support contact shown on the Google consent screen. Keep private data and credentials out of public issues.

## Learned Filing

The relay matches headers against the selected sender, thread or phrase. It excludes Never Scan addresses and stores the match and undo information in the encrypted SQLite store. It never creates a Gmail rule or sends mail to a model for this preview. Automatic junk screening remains independent. The web editing tab applies changes through existing local category rules. Android can request private corrections with an enrolled device signature. Notification permissions and a reader token alone cannot authorize a filing change.

## Android message controls

An enrolled device signs each mail change or send request. The relay checks the origin, device key, timestamp and a single-use request identifier. It stores a short-lived digest to prevent repeat submissions. The phone sends the reviewed recipients, subject and plain text to the relay for delivery through Gmail. Google credentials stay on the relay. Importance is a private MailCraft decision. Read flags and confirmed moves to Trash change Gmail. Notification grants cannot perform these actions.
