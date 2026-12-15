# Personal Mail for Android

**[MailCraft++ Mobile](https://github.com/monstercameron/mailcraft-plus-plus-mobile) is the standalone Android project.** Use it for new mobile development, setup and Android issues. This directory retains the original workspace build for the server repository. The two builds share the [reader API](../../relay) and Rust mail libraries. The instructions below apply to this checkout.

**Read-only preview · Android 13 or later · ARM64**

Sign in with your owner password and, if enrolled, an authenticator or recovery code. The phone connects to the Personal Mail Go relay. Gmail credentials, model keys and the database encryption key stay on the server. This reader has a separate app ID from the original MailCraft Android client.

* Inbox and Unread show unfiled messages. Important includes marked messages in private folders. The phone displays the browser's saved marks, rules' filing results, summaries and reminders.
* Search sends a query in a POST body to your relay. It covers sender, subject, category, folder, summaries and previews. Full body search is unavailable.
* Codes uses MailCraft's Rust detector on recent mail from the past hour. Missing or truncated previews can hide a code. Never-scan addresses suppress code detection, summaries and reminders. You can still read the message.
* Refresh reads the latest committed Gmail snapshot. Pages contain up to 30 messages. The phone keeps at most 120 loaded rows. Reopen the view to return to the beginning. A changed snapshot invalidates older pages. Oversized mail may have only a preview.
* The preview requires one synced Gmail account. It has no sending, deleting, mailbox editing, offline database or AI requests.

## HTML and images

The Android reader uses MailCraft’s Rust MIME and HTML readers to turn the visible message into native text, headings, emphasis, lists and quotes. It stacks table cells for narrow screens. Scripts, forms, sender fonts, remote backgrounds and embedded web pages cannot run. Unsupported or oversized formatting falls back to readable text. Tap an HTTPS link to inspect the destination before opening it outside MailCraft.

Images start hidden, including pictures embedded in the message. **Show once** lasts only for this view. **Image settings** lets you always show or keep blocking images for this email, or return to **Ask every time**. The choice stays on this device, keyed to the message and image sources. It never grants permission to the entire sender. Opening another message requires its own choice.

An approved remote image is fetched directly by the phone. The host may learn your IP address and when you opened the message. The reader uses a separate cookie-free HTTPS client, filters network destinations and rejects redirects. It skips tiny declared tracking pixels, but larger images can still track opens. Only bounded PNG, JPEG, GIF and WebP pictures are eligible. Some inline pictures, large downloads and complex layouts may be omitted.

## App lock

**Lock on exit** starts off. After a successful sign-in, anyone who can open the unlocked phone can read the mailbox. Select **Lock off** in the toolbar or **Folders → App lock** to change this. With the switch on, leaving the app hides the mail. **Lock now** also becomes available. Android chooses an enrolled strong fingerprint or face sensor. A phone without a supported biometric uses the owner password and any required second factor. The app never receives a fingerprint or face image.

**Sign out** removes the phone key and stops local mail alerts. To disconnect a lost phone, revoke **Android reader** and any separate **Android mail alerts** entry in web Security. Reconnect with owner sign-in if you change biometrics, revoke the device, restart the relay or reach the 30-day device limit.

## Appearance

Tap the appearance icon on the unlock screen or toolbar, or open **Folders → Appearance**. **System default** follows Android as it changes. **Light** and **Dark** override the phone setting until you choose another option. The choice stays on this device across locks and restarts.

## Background mail alerts

Unlock the reader, tap the bell, select **Enable alerts** and allow Android notifications. Use the same bell to turn them off. While the reader is open, the first Inbox page follows changes to the synced Gmail index. Switching apps stops the foreground timer. Background alerts follow the same privacy rules with either lock setting.

The Go relay checks Gmail. Android schedules a small check roughly every 15 minutes when connected and battery allows. Sleep and power management can delay delivery. Multiple arrivals produce one private notification without sender, subject, body or codes. Opening the reader loads current mail after sign-in. There is no always-on phone connection or third-party push service.

The signed-in reader can request a separate grant at `/reader/v1/alerts`. Android Keystore protects the locally stored grant and random cursor. The grant can only check `/reader/v1/arrival` and log itself out. A new Gmail UID advances the cursor, so restoring messages into Gmail Inbox can also trigger an alert. Revoke **Android mail alerts** under Security on the web. Grants expire after 90 days or a relay restart. When prompted, unlock and enable alerts again.

## Security boundary

The HTTPS relay accepts JSON POSTs at `/reader/v1/login`, `/reader/v1/page`, `/reader/v1/status` and `/reader/v1/logout`. A reader token cannot authenticate a browser session. It lives in memory for up to 15 minutes. The reader checks its status every ten seconds in the foreground. A stolen token can read mail until rotation, expiry or revocation.

The Android reader registers a P-256 public key during owner sign-in. The private key stays on the phone. With biometrics enabled Android Keystore requires a strong biometric for each signature. Password-only lock mode uses a temporary key discarded on exit. The relay keeps the registration in memory for up to 30 days. A fresh one-minute challenge from `/reader/v1/challenge` must be signed to rotate the access token via `/reader/v1/resume`. Changing lock mode also requires a signature from the current key. `/reader/v1/pause` retires a locked reader's access token without removing its device registration. A network outage can delay server-side invalidation. No owner password, authenticator code or reader token is saved to disk.

Use a trusted TLS endpoint. Keep request bodies, Authorization, X-Reader-Arrival and X-Reader-Token out of proxy logs. The optional extra browser sync encryption does not cover these routes. The release app uses system certificate trust, blocks cleartext and refuses redirects. Debug builds use a temporary test certificate with a fixed emulator origin.

The reader requests a secure window and excludes app data from backups. Copied codes are flagged sensitive. Clearing the clipboard after a minute is best effort and only applies to an unchanged copy. Other software may retain clipboard data.

## Build

Use JDK 21, Android SDK platform 37.0, build tools 36.0.0, NDK 27.2.12479018 or compatible, Go 1.27.5 or later and a current Rust toolchain. This Windows ARM64 example starts at the repository root.

```powershell
rustup target add aarch64-linux-android
$env:CARGO_TARGET_AARCH64_LINUX_ANDROID_LINKER = "$env:ANDROID_HOME/ndk/27.2.12479018/toolchains/llvm/prebuilt/windows-x86_64/bin/aarch64-linux-android33-clang.cmd"
cargo build --locked -p personal-reader --target aarch64-linux-android
$lib = "apps/mailcraft-personal/src/main/jniLibs/arm64-v8a"
New-Item -ItemType Directory -Force -Path $lib
Copy-Item target/aarch64-linux-android/debug/libpersonal_reader.so $lib
```

Rebuild the bridge after changing Rust code. For distribution build and copy the corresponding release library. From this directory, `./gradlew assembleRelease -PreaderOrigin=https://mail.example.org` builds an unsigned APK. Set your own HTTPS origin at build time and sign privately.

## Offer the Android download

Build with the same HTTPS origin as the relay. Sign the release with a private Android signing key and verify it with `apksigner verify --print-certs`. Keep that key for upgrades. Mount a directory containing just the signed `MailCraft.apk` read-only at `/site/android` in the relay container. Do not include any keys, credentials or user data in the APK or mount.

On an HTTPS site with owner sign-in enabled, the lock screen links to `/android/MailCraft.apk` when the file is present. Both lock screens show the APK version and a selectable MD5 checksum. The relay reads the version from the signed asset generated from Android’s `versionName` and computes the checksum once per file. Replace the APK by atomic rename to refresh both values. For automated checks, use `X-APK-Version` and `X-APK-MD5` on a HEAD request. Older APKs without the asset show only the checksum. Use the signing certificate to verify authenticity. This single file is publicly downloadable. Readers must still sign in to access mail. Remove the file to withdraw the download.

## Emulator checks

Start a dedicated ARM64 emulator and set ANDROID_SERIAL to its serial. The fixture creates a fresh encrypted SQLite database, sample messages and a temporary certificate. Start it at the repository root.

```powershell
$env:MAILCRAFT_READER_QA = Join-Path (Get-Location) "apps/mailcraft-personal/src/debug/res/raw"
Set-Location relay
go test -timeout 65m -count=1 -v -run '^TestReaderEmulator$' .
```

Wait for the synthetic reader to be ready. In another terminal run these commands from apps/mailcraft-personal.

```powershell
adb reverse tcp:18443 tcp:18443
./gradlew.bat assembleDebug assembleDebugAndroidTest
adb install -r build/outputs/apk/debug/PersonalReader-debug.apk
adb install -r build/outputs/apk/androidTest/debug/PersonalReader-debug-androidTest.apk
adb shell am instrument -w work.mailcraft.personal.qa.test/androidx.test.runner.AndroidJUnitRunner
adb reverse --remove tcp:18443
```

Removing the generated public certificate at `src/debug/res/raw/reader_test_ca.pem` stops the fixture. Rebuild and reinstall the debug app whenever the fixture restarts. The gallery test renders only synthetic Compose state.
