// SDP helpers for RTP header extensions (a=extmap, RFC 8285).
//
// The client strips the playout-delay extension from its offer when low-latency playback is off, and reports whether
// the gateway's answer negotiated it. Both decisions must look at the URI field of an a=extmap line and compare it
// exactly; a substring search over the line or the whole SDP would also match the URI inside another attribute or
// inside a longer URI (CodeQL js/incomplete-url-substring-sanitization).
//
// Loaded with <script> it defines window.Y2Sdp; required from Node it sets module.exports (unit tests).
(function (root) {
  'use strict';

  const PLAYOUT_DELAY_URI = 'http://www.webrtc.org/experiments/rtp-hdrext/playout-delay';

  // a=extmap:<id>[/<direction>] <URI> [<extension attributes>]
  const EXTMAP_RE = /^a=extmap:([0-9]{1,3})(?:\/(sendrecv|sendonly|recvonly|inactive))?[ ]+([^ ]+)(?:[ ]+.*)?$/;

  // parseExtmap returns { id, direction, uri } for an a=extmap line, or null for any other line.
  function parseExtmap(line) {
    if (typeof line !== 'string') return null;
    const m = EXTMAP_RE.exec(line);
    if (!m) return null;
    const id = Number(m[1]);
    if (id < 1 || id > 255) return null;
    return { id, direction: m[2] || '', uri: m[3] };
  }

  // isPlayoutDelayUri reports whether uri is exactly the playout-delay extension URI.
  // The string must match byte for byte (the gateway negotiates extensions by exact URI as well), and the parsed
  // URL must have the expected scheme, host, port and path with no credentials, query or fragment.
  function isPlayoutDelayUri(uri) {
    if (typeof uri !== 'string' || uri !== PLAYOUT_DELAY_URI) return false;
    let u;
    try {
      u = new URL(uri);
    } catch (_) {
      return false;
    }
    return u.protocol === 'http:' && u.hostname === 'www.webrtc.org' && u.port === '' &&
      u.pathname === '/experiments/rtp-hdrext/playout-delay' && u.search === '' && u.hash === '' &&
      u.username === '' && u.password === '';
  }

  function isPlayoutDelayLine(line) {
    const e = parseExtmap(line);
    return !!e && isPlayoutDelayUri(e.uri);
  }

  // stripPlayoutDelay removes the a=extmap lines whose URI is the playout-delay extension and keeps every other line.
  function stripPlayoutDelay(sdp) {
    return sdp.split('\r\n').filter((l) => !isPlayoutDelayLine(l)).join('\r\n');
  }

  // hasPlayoutDelay reports whether the SDP has an a=extmap line for the playout-delay extension.
  function hasPlayoutDelay(sdp) {
    if (typeof sdp !== 'string') return false;
    return sdp.split(/\r?\n/).some(isPlayoutDelayLine);
  }

  const api = { PLAYOUT_DELAY_URI, parseExtmap, isPlayoutDelayUri, stripPlayoutDelay, hasPlayoutDelay };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Sdp = api;
})(typeof window !== 'undefined' ? window : globalThis);
