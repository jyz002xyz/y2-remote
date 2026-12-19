// The second session secret ("binding"). The gateway returns it when a login or enrollment succeeds; it is kept
// in localStorage, which belongs to this Origin only (scheme, host and port), and sent with every API request
// (X-Y2-Binding header) and with the WebSocket (as a subprotocol). The session cookie alone is not enough, because
// browsers send cookies to every port of the same host.
(function () {
  'use strict';
  const KEY = 'y2-remote.binding';
  const WS_PROTOCOL = 'y2-remote.v1';
  const WS_BINDING_PREFIX = 'y2-binding.';
  let mem = null; // used when localStorage is not available

  function get() {
    try { return localStorage.getItem(KEY) || mem; } catch (_) { return mem; }
  }
  function set(v) {
    mem = v || null;
    try {
      if (v) localStorage.setItem(KEY, v); else localStorage.removeItem(KEY);
    } catch (_) { /* keep working with the in-memory value */ }
  }
  function clear() { set(null); }
  // Headers to add to an API request
  function headers(h) {
    const out = Object.assign({}, h || {});
    const b = get();
    if (b) out['X-Y2-Binding'] = b;
    return out;
  }
  // Subprotocols to offer when opening the WebSocket
  function wsProtocols() {
    const b = get();
    return b ? [WS_PROTOCOL, WS_BINDING_PREFIX + b] : [WS_PROTOCOL];
  }
  const api = { get, set, clear, headers, wsProtocols };
  if (typeof module !== 'undefined' && module.exports) module.exports = api; // unit tests (node)
  if (typeof window !== 'undefined') window.Y2Session = api;
})();
