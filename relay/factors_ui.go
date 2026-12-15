// SPDX-License-Identifier: MIT
package main

// Shared by the signed-out document, dirty-lock screen and protected settings.
const factorBrowserJS = `(function () {
  "use strict";
  const byID = id => document.getElementById(id);
  const capable = window.isSecureContext && typeof window.PublicKeyCredential === "function" && navigator.credentials;

  async function post(path, payload) {
    const res = await fetch("/auth/" + path, {
      method:"POST", cache:"no-store", redirect:"error", credentials:"same-origin",
      headers:{"Content-Type":"application/json","X-Personal-Mail":"1"},
      body:JSON.stringify(payload)
    });
    if (res.status === 204) return null;
    const data = await res.json().catch(() => null);
    if (!res.ok || !data) throw new Error(data?.error || "Could not verify your request. Please try again.");
    return data;
  }

  // Fallback for older browsers without WebAuthn JSON conversion.
  function decode(value) {
    return Uint8Array.from(atob(value.replace(/-/g,"+").replace(/_/g,"/")), c => c.charCodeAt(0));
  }
  function encode(buf) {
    return btoa(Array.from(new Uint8Array(buf), b => String.fromCharCode(b)).join(""))
      .replace(/\+/g,"-").replace(/\//g,"_").replace(/=+$/,"");
  }
  function options(data, create) {
    const parse = create ? "parseCreationOptionsFromJSON" : "parseRequestOptionsFromJSON";
    if (PublicKeyCredential[parse]) return PublicKeyCredential[parse](data);
    data.challenge = decode(data.challenge);
    if (data.user) data.user.id = decode(data.user.id);
    for (const item of (data.allowCredentials || data.excludeCredentials || [])) item.id = decode(item.id);
    return data;
  }
  function serialize(credential) {
    if (credential.toJSON) return credential.toJSON();
    const resp = credential.response;
    const response = {};
    for (const field of ["clientDataJSON","authenticatorData","signature","userHandle","attestationObject"]) {
      if (resp[field]) response[field] = encode(resp[field]);
    }
    if (resp.getTransports) response.transports = resp.getTransports();
    return {
      id: credential.id, rawId: encode(credential.rawId), type: credential.type,
      clientExtensionResults:credential.getClientExtensionResults(), response
    };
  }
  async function passkey(data, create) {
    try {
      const publicKey = options(data.publicKey, create);
      const credential = create ? await navigator.credentials.create({publicKey}) :
        await navigator.credentials.get({publicKey});
      return serialize(credential);
    } catch (err) {
      if (err.name === "InvalidStateError") throw new Error("This passkey is already registered.");
      throw new Error("Passkey verification cancelled or unavailable. Try again or use your password.");
    }
  }
`

const factorLoginJS = factorBrowserJS + `
  if (!capable || !navigator.credentials.get) return;
  window.mailPasskeySignIn = async function () {
    const data = await post("passkeys/begin", {});
    const result = await post("passkeys/finish", await passkey(data, false));
    if (result !== null) throw new Error("Unexpected sign-in response.");
  };
  const box = byID("passkey-box");
  if (!box) return;
  const btn = byID("passkey-btn");
  const status = byID("passkey-status");
  box.hidden = false;
  btn.addEventListener("click", async () => {
    btn.disabled = true;
    btn.textContent = "Waiting for passkey…";
    status.hidden = true;
    try {
      await window.mailPasskeySignIn();
      location.replace("/");
    } catch (error) {
      status.textContent = error.message;
      status.hidden = false;
    } finally {
      btn.disabled = false;
      btn.textContent = "Sign in with passkey";
    }
  });
})();
`

const factorSettingsHTML = `<section id="factors-section" aria-labelledby="factors-heading">
  <h2 id="factors-heading">Sign-in options</h2>
  <p class="factors-intro">Keep your password for the first sign-in after a server restart. Choose how to sign in the rest of the time.</p>
  <p id="factors-error" role="alert" hidden></p>
  <p id="factors-notice" role="status" aria-live="polite" hidden></p>

  <section id="factors-recovery-panel" aria-labelledby="factors-recovery-heading" hidden>
    <h3 id="factors-recovery-heading">Save your one-time recovery codes</h3>
    <p>Each recovery code works once if you lose access to your authenticator app. Save them offline now. They disappear when you switch tabs or after three minutes.</p>
    <ul id="factors-recovery-list"></ul>
    <button id="factors-recovery-done" type="button">I saved these recovery codes</button>
  </section>

  <section aria-labelledby="factors-totp-heading">
    <h3 id="factors-totp-heading">Two-step verification</h3>
    <p id="factors-totp-status">Checking status…</p>
    <p id="factors-totp-remaining" hidden></p>

    <form method="post" id="factors-totp-start-form" hidden>
      <p>Require a fresh six-digit code when signing in with a password. Enabling this signs out other sessions.</p>
      <label for="factors-totp-start-password">Owner password</label>
      <input id="factors-totp-start-password" name="password" type="password" autocomplete="current-password" maxlength="1024" required>
      <button id="factors-totp-start-btn" type="submit">Set up authenticator app</button>
    </form>

    <div id="factors-totp-confirm-panel" hidden>
      <p>Use Google Authenticator or another compatible app. The setup key disappears when you switch tabs.</p>
      <figure id="factors-totp-figure">
        <img id="factors-totp-qr" alt="Authenticator app setup QR code" width="220" height="220">
        <figcaption>Manual setup key <code id="factors-totp-secret"></code></figcaption>
      </figure>
      <form method="post" id="factors-totp-confirm-form">
        <label for="factors-totp-confirm-code">6-digit authenticator code</label>
        <input id="factors-totp-confirm-code" name="code" type="text" inputmode="numeric" autocomplete="one-time-code" autocapitalize="off" autocorrect="off" spellcheck="false" maxlength="64" required>
        <button id="factors-totp-confirm-btn" type="submit">Confirm authenticator app</button>
        <button id="factors-totp-cancel-btn" type="button">Cancel</button>
      </form>
    </div>

    <div id="factors-totp-manage" hidden>
      <details id="factors-totp-recover-details">
        <summary>Generate new recovery codes</summary>
        <form method="post" id="factors-totp-recover-form">
          <p>Generating new recovery codes invalidates any unused previous recovery codes.</p>
          <label for="factors-totp-recover-password">Owner password</label>
          <input id="factors-totp-recover-password" name="password" type="password" autocomplete="current-password" maxlength="1024" required>
          <label for="factors-totp-recover-code">Authenticator or recovery code</label>
          <input id="factors-totp-recover-code" name="code" type="text" autocomplete="one-time-code" autocapitalize="off" autocorrect="off" spellcheck="false" maxlength="64" required>
          <button id="factors-totp-recover-btn" type="submit">Generate new recovery codes</button>
        </form>
      </details>

      <details id="factors-totp-disable-details">
        <summary>Disable authenticator app</summary>
        <form method="post" id="factors-totp-disable-form">
          <p>Disabling two-step verification invalidates all remaining recovery codes.</p>
          <label for="factors-totp-disable-password">Owner password</label>
          <input id="factors-totp-disable-password" name="password" type="password" autocomplete="current-password" maxlength="1024" required>
          <label for="factors-totp-disable-code">Authenticator or recovery code</label>
          <input id="factors-totp-disable-code" name="code" type="text" autocomplete="one-time-code" autocapitalize="off" autocorrect="off" spellcheck="false" maxlength="64" required>
          <button id="factors-totp-disable-btn" type="submit">Disable authenticator app</button>
        </form>
      </details>
    </div>
  </section>

  <section aria-labelledby="factors-passkeys-heading">
    <h3 id="factors-passkeys-heading">Passkeys</h3>
    <p>Use Windows Hello, Face ID, a fingerprint or a security key instead of your password and code.</p>
    <p id="factors-passkeys-unsupported" hidden></p>
    <p id="factors-passkeys-empty" hidden>No passkeys registered.</p>
    <ul id="factors-passkeys-list" hidden></ul>

    <form method="post" id="factors-passkey-remove-form" hidden>
      <p id="factors-passkey-remove-prompt"></p>
      <label for="factors-passkey-remove-password">Owner password</label>
      <input id="factors-passkey-remove-password" name="password" type="password" autocomplete="current-password" maxlength="1024" required>
      <div id="factors-passkey-remove-code-wrap" hidden>
        <label for="factors-passkey-remove-code">Authenticator or recovery code</label>
        <input id="factors-passkey-remove-code" name="code" type="text" autocomplete="one-time-code" autocapitalize="off" autocorrect="off" spellcheck="false" maxlength="64">
      </div>
      <button id="factors-passkey-remove-btn" type="submit">Remove passkey</button>
      <button id="factors-passkey-remove-cancel" type="button">Cancel</button>
    </form>

    <form method="post" id="factors-passkey-add-form" hidden>
      <label for="factors-passkey-name">Passkey name</label>
      <input id="factors-passkey-name" name="name" type="text" maxlength="64" placeholder="e.g. Windows Hello or Face ID" required>
      <label for="factors-passkey-add-password">Owner password</label>
      <input id="factors-passkey-add-password" name="password" type="password" autocomplete="current-password" maxlength="1024" required>
      <div id="factors-passkey-add-code-wrap" hidden>
        <label for="factors-passkey-add-code">Authenticator or recovery code</label>
        <input id="factors-passkey-add-code" name="code" type="text" autocomplete="one-time-code" autocapitalize="off" autocorrect="off" spellcheck="false" maxlength="64">
      </div>
      <button id="factors-passkey-add-btn" type="submit">Add passkey</button>
    </form>
  </section>
</section>`

const factorSettingsJS = factorBrowserJS + `
  const el = id => byID("factors-" + id);
  const root = el("section");
  if (!root) return;
  const start = el("totp-start-form");
  const confirmPanel = el("totp-confirm-panel");
  const recovery = el("recovery-panel");
  const removal = el("passkey-remove-form");
  const add = el("passkey-add-form");
  const notice = el("notice");
  const problem = el("error");
  let pending = "";
  let busy = false;
  let timer;

  function announce(message = "", error = false) {
    notice.hidden = error || !message;
    problem.hidden = !error;
    (error ? problem : notice).textContent = message;
  }
  function clearQR() {
    el("totp-qr").removeAttribute("src");
    el("totp-secret").textContent = "";
    el("totp-figure").hidden = true;
  }
  function clearRecovery() {
    recovery.hidden = true;
    el("recovery-list").replaceChildren();
  }
  function cancelEnrollment() {
    clearQR();
    confirmPanel.hidden = true;
    start.hidden = false;
    el("totp-confirm-code").value = "";
  }
  function hideSecrets() {
    clearQR();
    clearRecovery();
    for (const input of root.querySelectorAll("input")) input.value = "";
  }
  function expire() {
    clearTimeout(timer);
    timer = setTimeout(() => {
      hideSecrets();
      if (!confirmPanel.hidden) cancelEnrollment();
      announce("Setup information hidden. You can generate new recovery codes if needed.");
    }, 3 * 60 * 1000);
  }
  window.addEventListener("pagehide",hideSecrets);
  document.addEventListener("visibilitychange",() => {
    if (document.hidden) hideSecrets();
  });
  el("totp-cancel-btn").addEventListener("click",cancelEnrollment);
  el("recovery-done").addEventListener("click",() => {
    clearTimeout(timer);
    clearRecovery();
  });
  el("passkey-remove-cancel").addEventListener("click",() => {
    pending = "";
    removal.reset();
    removal.hidden = true;
  });
  function showCodes(codes) {
    clearRecovery();
    if (document.hidden) return;
    for (const value of codes) {
      const li = document.createElement("li");
      const code = document.createElement("code");
      code.textContent = value;
      li.append(code);
      el("recovery-list").append(li);
    }
    recovery.hidden = false;
    recovery.scrollIntoView({block:"nearest"});
    expire();
  }

  function render(data) {
    const enabled = data.totp;
    el("totp-status").textContent = enabled ? "Enabled for password sign-in" : "Off";
    el("totp-remaining").textContent = data.remaining + " unused recovery codes";
    el("totp-remaining").hidden = !enabled;
    start.hidden = enabled;
    el("totp-manage").hidden = !enabled;
    confirmPanel.hidden = true;
    clearQR();
    for (const action of ["add","remove"]) {
      el("passkey-" + action + "-code-wrap").hidden = !enabled;
      el("passkey-" + action + "-code").required = enabled;
    }
    const available = !!(data.supportsPasskeys && capable && navigator.credentials.create);
    add.hidden = !available;
    el("passkeys-unsupported").hidden = available;
    el("passkeys-unsupported").textContent = "Use a browser that supports passkeys over HTTPS.";
    removal.hidden = true;
    pending = "";
    const list = el("passkeys-list");
    list.replaceChildren();
    list.hidden = !data.passkeys.length;
    el("passkeys-empty").hidden = !!data.passkeys.length;
    for (const key of data.passkeys) {
      const li = document.createElement("li");
      const remove = document.createElement("button");
      remove.type = "button";
      remove.textContent = "Remove";
      remove.setAttribute("aria-label", "Remove " + key.name);
      remove.addEventListener("click", () => {
        pending = key.id;
        removal.reset();
        removal.hidden = false;
        el("passkey-remove-prompt").textContent = "Remove " + key.name + " and sign out other sessions?";
        el("passkey-remove-password").focus();
      });
      li.append(key.name + " ",remove);
      list.append(li);
    }
  }

  function submit(form, action, success) {
    form.addEventListener("submit", async event => {
      event.preventDefault();
      if (busy) return;
      busy = true;
      announce();
      const button = form.querySelector("button[type=submit]");
      button.disabled = true;
      const data = Object.fromEntries(new FormData(form));
      for (const input of form.querySelectorAll("input")) input.value = "";
      if (action === "remove") data.id = pending;
      try {
        let result = await post("factors/" + action, data);
        if (action === "register") {
          result = await post("factors/registered", await passkey(result,true));
        }
        if (action === "start") {
          if (document.hidden) return;
          clearRecovery();
          el("totp-secret").textContent = result.secret;
          el("totp-qr").src = "data:image/png;base64," + result.qr;
          el("totp-figure").hidden = false;
          start.hidden = true;
          confirmPanel.hidden = false;
          el("totp-confirm-code").focus();
          expire();
          return;
        }
        if (result.recovery) {
          clearQR();
          showCodes(result.recovery);
          result = await post("factors/status",{});
        } else {
          clearRecovery();
          clearTimeout(timer);
        }
        render(result);
        for (const details of root.querySelectorAll("details")) details.open = false;
        announce(success);
      } catch (error) {
        announce(error.message,true);
      } finally {
        button.disabled = false;
        busy = false;
      }
    });
  }
  submit(start,"start");
  submit(el("totp-confirm-form"),"confirm","Authenticator enabled. Other sessions have been signed out.");
  submit(el("totp-recover-form"),"recover","New recovery codes generated.");
  submit(el("totp-disable-form"),"disable","Authenticator disabled.");
  submit(add,"register","Passkey added.");
  submit(removal,"remove","Passkey removed. Other sessions have been signed out.");
  post("factors/status",{}).then(render).catch(error => {
    el("totp-status").textContent = "Status unavailable";
    announce(error.message,true);
  });
})();
`
