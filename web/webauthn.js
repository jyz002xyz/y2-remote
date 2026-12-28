// Shared WebAuthn (passkey) code used by login.js and admin.js. No external dependencies.
'use strict';

const Y2Auth = (() => {
  const msg = window.Y2I18n.msg;
  const b64urlToBuf = (s) => {
    const pad = '='.repeat((4 - (s.length % 4)) % 4);
    const bin = atob((s + pad).replace(/-/g, '+').replace(/_/g, '/'));
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out.buffer;
  };
  const bufToB64url = (buf) => {
    const b = new Uint8Array(buf);
    let s = '';
    for (let i = 0; i < b.length; i++) s += String.fromCharCode(b[i]);
    return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  };

  // Convert the server's (go-webauthn) JSON into the shape the browser API expects
  function creationOptions(o) {
    const pk = { ...o.publicKey };
    pk.challenge = b64urlToBuf(pk.challenge);
    pk.user = { ...pk.user, id: b64urlToBuf(pk.user.id) };
    if (pk.excludeCredentials) {
      pk.excludeCredentials = pk.excludeCredentials.map((c) => ({ ...c, id: b64urlToBuf(c.id) }));
    }
    return { publicKey: pk };
  }

  function requestOptions(o) {
    const pk = { ...o.publicKey };
    pk.challenge = b64urlToBuf(pk.challenge);
    if (pk.allowCredentials) {
      pk.allowCredentials = pk.allowCredentials.map((c) => ({ ...c, id: b64urlToBuf(c.id) }));
    }
    return { publicKey: pk };
  }

  function credentialJSON(cred) {
    const r = cred.response;
    const out = {
      id: cred.id,
      rawId: bufToB64url(cred.rawId),
      type: cred.type,
      authenticatorAttachment: cred.authenticatorAttachment || undefined,
      clientExtensionResults: cred.getClientExtensionResults ? cred.getClientExtensionResults() : {},
      response: { clientDataJSON: bufToB64url(r.clientDataJSON) },
    };
    if (r.attestationObject) {
      out.response.attestationObject = bufToB64url(r.attestationObject);
      if (r.getTransports) out.response.transports = r.getTransports();
    } else {
      out.response.authenticatorData = bufToB64url(r.authenticatorData);
      out.response.signature = bufToB64url(r.signature);
      if (r.userHandle) out.response.userHandle = bufToB64url(r.userHandle);
    }
    return out;
  }

  // An error response of the API. message is the gateway's human-readable message (English; shown translated)
  class APIError extends Error {
    constructor(status, body) {
      super((body && body.message) || `HTTP ${status}`);
      this.status = status;
      this.code = body && body.error;
    }
  }

  // An error raised by this client. msg is a translatable message (Y2I18n.msg); message is its English text
  class ClientError extends Error {
    constructor(m) {
      super(window.Y2I18n.text(m, true));
      this.msg = m;
    }
  }

  async function api(method, path, body) {
    const opt = { method, credentials: 'same-origin', headers: window.Y2Session.headers() };
    if (body !== undefined) {
      opt.headers['Content-Type'] = 'application/json';
      opt.body = JSON.stringify(body);
    }
    const res = await fetch(path, opt);
    let data = null;
    try { data = await res.json(); } catch (_) { /* no body */ }
    if (!res.ok) throw new APIError(res.status, data);
    return data;
  }

  // Log in with a passkey (discoverable credential). On success the session cookie is set
  async function login() {
    const begin = await api('POST', '/api/login/begin', {});
    const cred = await navigator.credentials.get(requestOptions(begin.options));
    if (!cred) throw new ClientError(msg('No passkey was selected'));
    return keepBinding(await api('POST', '/api/login/finish', { ceremony: begin.ceremony, credential: credentialJSON(cred) }));
  }

  // Register a passkey with an enrollment token. On success the browser is logged in right away
  async function register(token) {
    const begin = await api('POST', '/api/register/begin', { token });
    const cred = await navigator.credentials.create(creationOptions(begin.options));
    if (!cred) throw new ClientError(msg('No passkey was created'));
    return keepBinding(await api('POST', '/api/register/finish', { ceremony: begin.ceremony, credential: credentialJSON(cred) }));
  }

  // Keep the second session secret returned with a successful login or enrollment (web/session.js)
  function keepBinding(r) {
    if (r && r.binding) window.Y2Session.set(r.binding);
    if (r) delete r.binding;
    return r;
  }

  async function logout() {
    try {
      return await api('POST', '/api/logout', {});
    } finally {
      window.Y2Session.clear();
    }
  }

  function supported() {
    return !!(window.PublicKeyCredential && navigator.credentials && window.isSecureContext);
  }

  // describeError returns a message (Y2I18n.msg, or a plain string) describing e. Show it with Y2I18n.text or
  // Y2I18n.setText; Y2I18n.text(m, true) gives the English text for logs. A message from the gateway (APIError,
  // including the 'locked' rate-limit error) is used as the key, so a Japanese translation can be added to
  // web/i18n/ja.js; without one it is shown in English.
  function describeError(e) {
    if (e && e.name === 'NotAllowedError') return msg('Cancelled or timed out');
    if (e && e.name === 'InvalidStateError') return msg('This authenticator is already registered');
    if (e && e.name === 'SecurityError') return msg('Passkeys cannot be used at this URL (the RP ID does not match the URL you opened)');
    if (e instanceof ClientError) return e.msg;
    if (e instanceof APIError) return msg(e.message);
    return (e && e.message) || String(e);
  }

  return { api, login, register, logout, supported, describeError, requestOptions, credentialJSON };
})();
