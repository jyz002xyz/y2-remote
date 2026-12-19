// WebAuthn（パスキー）の共通処理。login.js と admin.js から使う。外部依存なし。
'use strict';

const Y2Auth = (() => {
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

  // サーバー（go-webauthn）の JSON をブラウザ API の形にする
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

  class APIError extends Error {
    constructor(status, body) {
      super((body && body.message) || `HTTP ${status}`);
      this.status = status;
      this.code = body && body.error;
    }
  }

  async function api(method, path, body) {
    const opt = { method, credentials: 'same-origin', headers: {} };
    if (body !== undefined) {
      opt.headers['Content-Type'] = 'application/json';
      opt.body = JSON.stringify(body);
    }
    const res = await fetch(path, opt);
    let data = null;
    try { data = await res.json(); } catch (_) { /* 本文なし */ }
    if (!res.ok) throw new APIError(res.status, data);
    return data;
  }

  // パスキーでログインする（discoverable credential）。成功するとセッション Cookie が設定される
  async function login() {
    const begin = await api('POST', '/api/login/begin', {});
    const cred = await navigator.credentials.get(requestOptions(begin.options));
    if (!cred) throw new Error('パスキーが選ばれませんでした');
    return api('POST', '/api/login/finish', { ceremony: begin.ceremony, credential: credentialJSON(cred) });
  }

  // 登録トークンでパスキーを登録する。成功するとそのままログイン状態になる
  async function register(token) {
    const begin = await api('POST', '/api/register/begin', { token });
    const cred = await navigator.credentials.create(creationOptions(begin.options));
    if (!cred) throw new Error('パスキーが作成されませんでした');
    return api('POST', '/api/register/finish', { ceremony: begin.ceremony, credential: credentialJSON(cred) });
  }

  async function logout() {
    return api('POST', '/api/logout', {});
  }

  function supported() {
    return !!(window.PublicKeyCredential && navigator.credentials && window.isSecureContext);
  }

  function describeError(e) {
    if (e && e.name === 'NotAllowedError') return 'キャンセルされたか、時間切れになりました';
    if (e && e.name === 'InvalidStateError') return 'この認証器は既に登録されています';
    if (e && e.name === 'SecurityError') return 'この URL ではパスキーを使えません（RP ID と開いている URL が一致していません）';
    if (e && e.code === 'locked') return e.message;
    return (e && e.message) || String(e);
  }

  return { api, login, register, logout, supported, describeError };
})();
