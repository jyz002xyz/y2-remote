// Unit tests for the terminal: web/termkeys.js and the parts of web/terminal.js that need no page.
// Run: node --test web/test/terminal.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const K = require('../termkeys.js');
const T = require('../terminal.js');

const none = {};
const find = (pages, f) => { for (const p of pages) for (const r of K.rowsOf(p)) for (const k of r) if (f(k)) return k; return null; };

test('the top and the bottom row stay where they are on every page', () => {
  const ids = (r) => r.map((k) => (k.kind === 'page' ? 'page' : k.id));
  const abc = K.rowsOf('abc');
  for (const p of ['num', 'sym', 'fn']) {
    const rows = K.rowsOf(p);
    assert.equal(rows.length, 5);
    assert.deepEqual(ids(rows[0]), ids(abc[0]));
    assert.deepEqual(ids(rows[4]), ids(abc[4]));
  }
  assert.deepEqual(ids(K.rowsOf('abc', true)[0]), ids(abc[0])); // the 12-key layout, too
});

test('ids are unique, and every printable ASCII character can be typed', () => {
  const typed = new Set();
  for (const p of ['abc', 'num', 'sym', 'fn']) {
    const keys = K.rowsOf(p).flat();
    assert.equal(new Set(keys.map((k) => k.id)).size, keys.length, p);
    for (const k of keys) for (const shift of [false, true]) { const s = k.kind === 'key' ? K.bytesOf(k, { shift }) : ''; if (s.length === 1) typed.add(s); }
  }
  for (let c = 32; c < 127; c++) assert.ok(typed.has(String.fromCharCode(c)), 'cannot type ' + String.fromCharCode(c));
});

test('what keys send', () => {
  const ch = (c) => find(['abc', 'num', 'sym', 'fn'], (k) => (k.letter || k.ch) === c);
  const code = (c) => find(['abc', 'fn'], (k) => k.code === c);
  for (const [k, m, want, app] of [
    [ch('c'), { ctrl: true }, '\x03'], [ch('c'), { ctrl: true, shift: true }, '\x03'], [ch('['), { ctrl: true }, '\x1b'], [ch('/'), { ctrl: true }, '\x1f'],
    [ch('x'), { alt: true }, '\x1bx'], [ch('/'), { shift: true }, '?'], [ch('q'), { shift: true }, 'Q'],
    [code('Enter'), none, '\r'], [code('Backspace'), none, '\x7f'], [code('Backspace'), { alt: true }, '\x1b\x7f'], [code('Escape'), none, '\x1b'],
    [code('Tab'), none, '\t'], [code('Tab'), { shift: true }, '\x1b[Z'], [code('Space'), { ctrl: true }, '\0'],
    [code('ArrowUp'), none, '\x1b[A'], [code('ArrowUp'), none, '\x1bOA', true], [code('ArrowLeft'), { ctrl: true }, '\x1b[1;5D', true],
    [code('Home'), none, '\x1b[H'], [code('Delete'), none, '\x1b[3~'], [code('Delete'), { shift: true }, '\x1b[3;2~'], [code('F1'), none, '\x1b[11~'],
  ]) assert.equal(K.bytesOf(k, m, app), want, JSON.stringify([k.id, m]));
});

test('moving a finger gives arrow keys, one direction at a time', () => {
  const got = [];
  const tr = K.createTracker((c) => got.push(c));
  tr.start(100, 100);
  for (let x = 100; x <= 148; x += 4) tr.move(x, 100 + (x - 100) / 6);
  assert.deepEqual(got, ['ArrowRight', 'ArrowRight', 'ArrowRight', 'ArrowRight']);
  got.length = 0;
  tr.start(0, 0);
  for (let y = 0; y >= -60; y -= 5) tr.move(0, y);
  assert.deepEqual(got, ['ArrowUp', 'ArrowUp']);
});

// japanese: an input whose conversions are answered with answer(), in the order they were asked
function japanese(table) {
  const asked = [], sent = [];
  const jp = K.createJapanese({ send: (s) => sent.push(s), changed() {}, convert: (r, s) => new Promise((resolve) => asked.push({ r, s, resolve })) });
  const answer = async () => { for (const q of asked.splice(0)) q.resolve(table[q.s ? `${q.r}/${q.s}` : q.r] || null); await new Promise(setImmediate); };
  const type = (s) => { for (const c of s) jp.type(c); };
  return { jp, asked, sent, answer, type };
}
const KANJI = { かんじ: { c: [{ t: '漢字', n: 3 }, { t: '感じ', n: 3 }] }, きょうは: { c: [{ t: '今日は', n: 4 }, { t: '今日', n: 3 }] }, 'きょうは/3': { c: [{ t: '今日', n: 3 }] }, は: { c: [{ t: '葉', n: 1 }] } };

test('Japanese: Enter sends the reading, Space chooses a candidate first', async () => {
  const { jp, sent, answer, type } = japanese(KANJI);
  type('kanji');
  assert.deepEqual(jp.parts(), [{ t: 'かんじ', on: false }]);
  assert.ok(jp.key('Enter'));
  assert.deepEqual(sent, ['かんじ']);
  assert.equal(jp.composing(), false);
  type('kanji');
  await answer();
  jp.key('Space');
  assert.deepEqual(jp.parts(), [{ t: '漢字', on: true }]);
  jp.key('Space');
  jp.key('Enter');
  assert.deepEqual(sent, ['かんじ', '感じ']);
  assert.equal(jp.key('Enter'), false); // nothing composed: the key goes to the terminal
});

test('Japanese: Space and Enter pressed before the candidates came wait for them', async () => {
  const { jp, asked, sent, answer, type } = japanese(KANJI);
  type('kanji');
  jp.key('Space');
  jp.key('Enter');
  assert.deepEqual(sent, []);
  assert.equal(asked.filter((q) => q.r === 'かんじ').length, 1); // asked once
  await answer();
  assert.deepEqual(sent, ['漢字']);
});

test('Japanese: without an answer, the reading and its katakana are there', async () => {
  const { jp, sent, answer, type } = japanese({});
  type('kanji');
  jp.key('Space');
  await answer();
  assert.deepEqual(jp.list().map((c) => c.t), ['かんじ', 'カンジ']);
  jp.kata();
  jp.key('Enter');
  assert.deepEqual(sent, ['カンジ']);
});

test('Japanese: candidates that were not there in time still come, unless something was chosen meanwhile', async () => {
  // (in steps: on a busy machine one long wait can end before the retries had their turn)
  const later = async () => { for (let i = 0; i < 12; i++) await new Promise((next) => setTimeout(next, 5)); };
  for (const chosen of [false, true]) {
    const asked = [];
    const jp = K.createJapanese({ send() {}, changed() {}, retryMs: 5, convert: (r) => new Promise((resolve) => asked.push({ r, resolve })) });
    for (const c of 'kanji') jp.type(c);
    if (chosen) jp.key('Space');
    for (const q of asked.splice(0)) q.resolve(null); // the dictionary is still being loaded
    await later();
    assert.equal(asked.length, chosen ? 0 : 1);
    if (chosen) continue;
    asked.pop().resolve(KANJI['かんじ']);
    await new Promise(setImmediate);
    assert.equal(jp.list()[0].t, '漢字');
    await later();
    assert.equal(asked.length, 0);
  }
  // It does not go on for ever
  let n = 0;
  const jp = K.createJapanese({ send() {}, changed() {}, retryMs: 1, convert: () => { n++; return Promise.resolve(null); } });
  jp.type('a');
  await later();
  assert.equal(n, 5);
});

test('Japanese: a candidate for the first phrase leaves the rest to convert', async () => {
  const { jp, sent, answer, type } = japanese(KANJI);
  type('kyouha');
  await answer();
  jp.key('ArrowLeft');
  await answer();
  assert.deepEqual(jp.parts(), [{ t: '今日', on: true }, { t: 'は', on: false }]);
  jp.key('Enter');
  assert.deepEqual(sent, ['今日']);
  assert.equal(jp.reading(), 'は');
  await answer();
  assert.deepEqual(jp.parts(), [{ t: '葉', on: true }]);
  jp.key('Escape');
  jp.key('Escape');
  assert.equal(jp.composing(), false);
  assert.deepEqual(sent, ['今日']);
});

test('Japanese: an answer for an older reading is not used, and control characters in one are not sent', async () => {
  const { jp, asked, type, sent } = japanese(KANJI);
  type('ka');
  const old = asked.splice(0);
  type('nji');
  for (const q of old) q.resolve({ c: [{ t: '蚊', n: 1 }] });
  for (const q of asked.splice(0)) q.resolve({ c: [{ t: 'x\ry', n: 3 }, { t: '\u009b2J', n: 3 }, { t: '長', n: 9 }, { t: 5, n: 1 }] });
  await new Promise(setImmediate);
  assert.deepEqual(jp.list().map((c) => c.t), ['かんじ', 'カンジ']);
  jp.commitAll();
  assert.deepEqual(sent, ['かんじ']);
});

test('pasted text loses its control characters', () => {
  assert.deepEqual(T.cleanPaste('ls -l\n'), { text: 'ls -l', lines: ['ls -l'], removed: 0 });
  assert.deepEqual(T.cleanPaste('a\r\nb\rc\td'), { text: 'a\nb\nc\td', lines: ['a', 'b', 'c\td'], removed: 0 });
  // the end of a bracketed paste, in both forms, would let the rest run
  const p = T.cleanPaste('echo \x1b[201~\u009b201~x\x03\x7f\u{1f600}');
  assert.equal(p.text, 'echo [201~201~x\u{1f600}');
  assert.equal(p.removed, 4);
});

test('pasted text loses what hides how it reads', () => {
  const p = T.cleanPaste('ec\u200bho \u202eabc\u2066 \ufeffx\u00ad\u2028y');
  assert.equal(p.text, 'echo abc xy');
  assert.equal(p.removed, 6);
  // the joiner of an emoji is seen; anywhere else it is not
  const family = '\u{1f468}\u{1f3fd}\u200d\u{1f469}\u200d\u{1f467} \u2764\ufe0f\u200d\u{1f525}';
  assert.deepEqual(T.cleanPaste(family), { text: family, lines: [family], removed: 0 });
  assert.equal(T.cleanPaste('l\u200ds \u{1f468}\u200d').text, 'ls \u{1f468}');
  assert.equal(T.cleanPaste('1\ufe0f\u20e3 \u2764\ufe0f').removed, 0);
  // Characters of other categories that are not seen either, and spaces that are none to a shell
  for (const c of ['\u3164', '\ufe00', '\u2065', '\u{e0080}', '\u{e0100}', '\u034f', '\uffa0', '\ufe0f', '\ufe0f\u200d']) {
    assert.equal(T.cleanPaste(`a${c}b`).text, 'ab', c.codePointAt(0).toString(16));
    assert.ok(T.cleanPaste(`a${c}b`).removed > 0);
  }
  assert.deepEqual(T.cleanPaste('ls\u00a0-l\u2800x\u3000y'), { text: 'ls -l x\u3000y', lines: ['ls -l x\u3000y'], removed: 2 });
  assert.ok(T.turns('x \u05d0 1 > 2 \u05d1') && T.turns('\u0627') && !T.turns('echo \u65e5\u672c \u00e9 \u{1f600}'));
});

test('messages are within what the gateway takes, and together are everything', () => {
  const b = new Uint8Array(40000).map((_, i) => i);
  const c = T.chunks(b);
  assert.ok(c.every((x) => x.length > 0 && x.length <= 16 << 10));
  assert.deepEqual(Buffer.concat(c), Buffer.from(b));
  assert.equal(T.chunks(new Uint8Array(0)).length, 0);
});

test('the wheel, and the kinds of characters', () => {
  assert.equal(T.wheel(-2, 0, 4), '\x1b[<64;1;5M\x1b[<64;1;5M');
  assert.equal(T.wheel(1, 9, 0), '\x1b[<65;10;1M');
  assert.equal(T.wheel(1000, 0, 0).match(/M/g).length, 50);
  assert.deepEqual([...'a/ あア漢|'].map(T.kindOf), [4, 4, 0, 1, 2, 3, 5]);
});

test('every code of the host has words of its own', () => {
  const dir = path.join(__dirname, '..', '..', 'gateway', 'internal');
  const src = fs.readFileSync(path.join(dir, 'shell', 'wire.go'), 'utf8');
  const codes = [...src.matchAll(/^\t(?:Err|End)\w+\s*=\s*"(\w+)"/gm)].map((m) => m[1]);
  assert.ok(codes.length >= 12);
  const other = T.reason('something else');
  for (const c of [...codes, 'stopped']) if (!['bad_request', 'internal'].includes(c)) assert.notEqual(T.reason(c), other, c);
});

test('the sequence for the newest line is the one that tmux knows', () => {
  const conf = fs.readFileSync(path.join(__dirname, '..', '..', 'gateway', 'internal', 'shell', 'tmux.conf'), 'utf8');
  const js = fs.readFileSync(path.join(__dirname, '..', 'terminal.js'), 'utf8');
  assert.equal(/NEWEST = '\\x1b([^']+)'/.exec(js)[1], /user-keys\[0\] "\\e([^"]+)"/.exec(conf)[1]);
});
