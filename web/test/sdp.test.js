// Unit tests for web/sdp.js (exact matching of the playout-delay RTP header extension).
// Run: node --test web/test/*.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const S = require('../sdp.js');

const URI = 'http://www.webrtc.org/experiments/rtp-hdrext/playout-delay';

test('the exact URI matches', () => {
  assert.equal(S.isPlayoutDelayUri(URI), true);
  assert.equal(S.PLAYOUT_DELAY_URI, URI);
});

test('look-alike URIs do not match', () => {
  const bad = [
    // another domain that contains the expected host name
    'http://www.webrtc.org.attacker.example/experiments/rtp-hdrext/playout-delay',
    'http://attacker.example/www.webrtc.org/experiments/rtp-hdrext/playout-delay',
    'http://www.webrtc.org@attacker.example/experiments/rtp-hdrext/playout-delay',
    'http://attacker-www.webrtc.org/experiments/rtp-hdrext/playout-delay',
    // the expected string in the path, query or fragment of another URL
    'http://attacker.example/?u=http://www.webrtc.org/experiments/rtp-hdrext/playout-delay',
    'http://attacker.example/#http://www.webrtc.org/experiments/rtp-hdrext/playout-delay',
    URI + '?x=1',
    URI + '#x',
    URI + '/extra',
    URI + '-v2',
    URI + 'x',
    // case differences, trailing dot, port, scheme, credentials, whitespace
    'http://WWW.WEBRTC.ORG/experiments/rtp-hdrext/playout-delay',
    'HTTP://www.webrtc.org/experiments/rtp-hdrext/playout-delay',
    'http://www.webrtc.org/experiments/rtp-hdrext/Playout-Delay',
    'http://www.webrtc.org./experiments/rtp-hdrext/playout-delay',
    'http://www.webrtc.org:80/experiments/rtp-hdrext/playout-delay',
    'http://www.webrtc.org:8080/experiments/rtp-hdrext/playout-delay',
    'https://www.webrtc.org/experiments/rtp-hdrext/playout-delay',
    'http://user:pass@www.webrtc.org/experiments/rtp-hdrext/playout-delay',
    ' ' + URI,
    URI + ' ',
    '',
    'urn:ietf:params:rtp-hdrext:sdes:mid',
  ];
  for (const u of bad) assert.equal(S.isPlayoutDelayUri(u), false, u);
  assert.equal(S.isPlayoutDelayUri(undefined), false);
  assert.equal(S.isPlayoutDelayUri(null), false);
});

test('parseExtmap reads only the URI field of a=extmap lines', () => {
  assert.deepEqual(S.parseExtmap(`a=extmap:12 ${URI}`), { id: 12, direction: '', uri: URI });
  assert.deepEqual(S.parseExtmap(`a=extmap:3/recvonly ${URI} attr`), { id: 3, direction: 'recvonly', uri: URI });
  assert.equal(S.parseExtmap(`a=fmtp:96 ${URI}`), null);
  assert.equal(S.parseExtmap(`a=extmap:0 ${URI}`), null);
  assert.equal(S.parseExtmap(`a=extmap:256 ${URI}`), null);
  assert.equal(S.parseExtmap(`a=extmap:x ${URI}`), null);
  assert.equal(S.parseExtmap(`a=extmap:5/bogus ${URI}`), null);
  // the URI as an extension attribute of another extension is not the extension's URI
  assert.equal(S.parseExtmap(`a=extmap:5 urn:example:other ${URI}`).uri, 'urn:example:other');
});

const offer = [
  'v=0',
  'm=video 9 UDP/TLS/RTP/SAVPF 96',
  'a=extmap:1 urn:ietf:params:rtp-hdrext:sdes:mid',
  `a=extmap:12 ${URI}`,
  `a=extmap:13 ${URI}-v2`,
  'a=extmap:14 http://www.webrtc.org.attacker.example/experiments/rtp-hdrext/playout-delay',
  `a=extmap:5 urn:example:other ${URI}`,
  `a=fmtp:96 note=${URI}`,
  `a=x-comment:${URI}`,
  '',
].join('\r\n');

test('stripPlayoutDelay removes only the exact extension line', () => {
  const out = S.stripPlayoutDelay(offer);
  const lines = out.split('\r\n');
  assert.equal(lines.some((l) => l === `a=extmap:12 ${URI}`), false);
  // everything else stays, in order, with CRLF line endings
  assert.deepEqual(lines, offer.split('\r\n').filter((l) => l !== `a=extmap:12 ${URI}`));
  assert.equal(S.hasPlayoutDelay(out), false);
});

test('hasPlayoutDelay looks at extmap URIs only', () => {
  assert.equal(S.hasPlayoutDelay(offer), true);
  assert.equal(S.hasPlayoutDelay(S.stripPlayoutDelay(offer)), false);
  // the URI only inside other attributes, look-alike URIs, or as an attribute value: not negotiated
  const lookalike = [
    'v=0',
    `a=extmap:13 ${URI}-v2`,
    'a=extmap:14 http://www.webrtc.org.attacker.example/experiments/rtp-hdrext/playout-delay',
    'a=extmap:15 http://WWW.WEBRTC.ORG/experiments/rtp-hdrext/playout-delay',
    `a=extmap:5 urn:example:other ${URI}`,
    `a=fmtp:96 note=${URI}`,
    `s=${URI}`,
  ].join('\r\n');
  assert.equal(S.hasPlayoutDelay(lookalike), false);
  // LF-only line endings are accepted when reading
  assert.equal(S.hasPlayoutDelay(`v=0\na=extmap:2 ${URI}\n`), true);
  assert.equal(S.hasPlayoutDelay(undefined), false);
  assert.equal(S.hasPlayoutDelay(''), false);
});
