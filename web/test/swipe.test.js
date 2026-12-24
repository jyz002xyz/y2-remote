// Unit tests for swipe typing (E2): the decoder (web/swipe.js) and how the key pad (web/softkeys.js createKeyPad)
// tells swipes from taps, two-finger typing and the three-finger gesture.
// Run: node --test web/test/swipe.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const SW = require('../swipe.js');
const SG = require('../suggest.js');
const SK = require('../softkeys.js');

const dictDir = path.join(__dirname, '..', 'dict');
const dict = SG.parseDict(fs.readFileSync(path.join(dictDir, fs.readdirSync(dictDir).find((f) => /^en\.[0-9a-f]{16}\.txt$/.test(f))), 'utf8'));
const index = SW.buildIndex(dict);

// the own keyboard's rows: Tab 1.5 keys wide before Q, Ctrl 1.75 before A, Shift 2.25 before Z
const W = 60, H = 42;
const kb = { keys: {}, w: W, h: H };
[['qwertyuiop', 1.5], ['asdfghjkl', 1.75], ['zxcvbnm', 2.25]].forEach(([r, x0], y) => {
  [...r].forEach((c, x) => { kb.keys[c] = { x: (x0 + x + 0.5) * W, y: 200 + (y + 0.5) * H }; });
});

// a drawn path through the keys of a word: points every step px, off by up to wobble keys (always the same way)
function draw(word, wobble = 0, step = 9) {
  const out = [];
  let seed = 7;
  const rnd = () => { seed = (seed * 1103515245 + 12345) % 2147483648; return seed / 2147483648 - 0.5; };
  const at = [...SW.pathOf(word)].map((c) => ({ x: kb.keys[c].x + 2 * wobble * W * rnd(), y: kb.keys[c].y + 2 * wobble * H * rnd() }));
  at.forEach((p, i) => {
    if (i === 0) { out.push(p); return; }
    const q = at[i - 1], n = Math.max(1, Math.round(Math.hypot(p.x - q.x, p.y - q.y) / step));
    for (let k = 1; k <= n; k++) out.push({ x: q.x + (p.x - q.x) * k / n, y: q.y + (p.y - q.y) * k / n });
  });
  return out;
}
const words = (p, learned) => SW.decode(index, p, kb, learned).map((c) => c.word);

test('the path of a word: no apostrophes, a repeated letter once', () => {
  assert.equal(SW.pathOf('hello'), 'helo');
  assert.equal(SW.pathOf("don't"), 'dont');
  assert.equal(SW.pathOf('aaa'), 'a');
});

test('clean and slightly off paths give the word first', () => {
  assert.ok(words(draw('hello')).slice(0, 3).includes('hello')); // "help" is commoner and ends one key further
  for (const w of ['the', 'world', 'keyboard', 'remote', 'this', 'would', 'because', 'question', 'morning', 'people']) {
    assert.equal(words(draw(w))[0], w);
    assert.equal(words(draw(w, 0.25))[0], w, w + ' off by a quarter of a key');
  }
  assert.ok(words(draw('dont')).includes("don't"));
  const t = words(draw('to'));
  assert.ok(t.includes('to') && t.includes('too')); // the same path
  assert.ok(t.length <= SW.MAX_RESULTS);
  assert.equal(new Set(words(draw('house')).map((w) => w.toLowerCase())).size, words(draw('house')).length);
});

test('the size and the place of the keyboard do not matter', () => {
  const big = { keys: {}, w: W * 2, h: H * 3 };
  for (const [c, k] of Object.entries(kb.keys)) big.keys[c] = { x: k.x * 2 + 500, y: k.y * 3 - 40 };
  const p = draw('keyboard', 0.2).map((q) => ({ x: q.x * 2 + 500, y: q.y * 3 - 40 }));
  assert.equal(SW.decode(index, p, big, {})[0].word, 'keyboard');
  assert.equal(words(draw('keyboard'))[0], 'keyboard'); // and back again
});

test('learned words: one that is not in the dictionary after two uses; a used one before the others', () => {
  assert.ok(!words(draw('tailnet')).includes('tailnet'));
  assert.ok(!words(draw('tailnet'), { tailnet: { w: 'tailnet', n: 1 } }).includes('tailnet'));
  assert.equal(words(draw('tailnet'), { tailnet: { w: 'tailnet', n: 2 } })[0], 'tailnet');
  const plain = words(draw('to'));
  const other = plain[1];
  assert.equal(words(draw('to'), { [other.toLowerCase()]: { w: other, n: 10 } })[0], other);
});

test('a word that is also a property name of every object', () => {
  for (const w of ['constructor', 'valueof']) {
    const small = SW.buildIndex(SG.parseDict(`${w}\t60\nthe\t100\n`));
    const [c] = SW.decode(small, draw(w), kb, {});
    assert.equal(c.word, w);
    assert.ok(Object.values(c).every((v) => !Number.isNaN(v)), JSON.stringify(c));
  }
  assert.equal(words(draw('constructor'))[0], 'constructor');
});

test('nothing for no path, one place, a missing dictionary or keyboard', () => {
  assert.deepEqual(words([]), []);
  assert.deepEqual(words([{ x: 1, y: 1 }]), []);
  assert.deepEqual(words([{ x: 90, y: 210 }, { x: 90, y: 210 }]), []);
  assert.deepEqual(words([{ x: NaN, y: 1 }, { x: 2, y: NaN }]), []);
  assert.deepEqual(SW.decode(null, draw('the'), kb, {}), []);
  assert.deepEqual(SW.decode(index, draw('the'), { keys: {}, w: 0, h: 0 }, {}), []);
  assert.deepEqual(SW.decode(index, draw('the'), { keys: {}, w: 10, h: 10 }, {}), []);
});

// ---- the key pad ----

function pad(allow = () => true) {
  let t = 0;
  const out = [];
  const p = SK.createKeyPad({ now: () => t, setTimer: () => 1, clearTimer: () => {},
    swipe: (k) => (/^Key/.test(k.code) && allow() ? { w: 60, h: 42 } : null),
    emit: (a) => {
      if (a.t === 'press' || (a.t === 'swipe' && a.phase === 'move')) return;
      out.push(a.t === 'swipe' ? `swipe ${a.phase}` : a.t === 'gesture' ? `gesture ${a.ids.join(',')}` : `${a.t} ${a.key.code}`);
    } });
  return { p, out, advance: (ms) => { t += ms; } };
}
const A = { id: 'k-KeyA', code: 'KeyA', kind: 'key' };
const B = { id: 'k-KeyB', code: 'KeyB', kind: 'key' };
const SPACE = { id: 'k-Space', code: 'Space', kind: 'key', repeat: true };
const BS = { id: 'k-Backspace', code: 'Backspace', kind: 'key', repeat: true };
const SHIFT = { id: 'm-shift', mod: 'shift', code: 'ShiftLeft', kind: 'mod' };

test('a finger that goes on is a swipe and its key is not sent', () => {
  const { p, out, advance } = pad();
  p.down(1, A, 0, 0); advance(60); p.move(1, 30, 5); p.move(1, 70, 5); advance(60); p.move(1, 200, 5); p.up(1, 210, 5);
  assert.deepEqual(out, ['swipe start', 'swipe end']);
});

test('taps stay taps: a small slip, a slow press, a quick slip over the edge of the key', () => {
  const { p, out, advance } = pad();
  p.down(1, A, 0, 0); p.move(1, 25, 20); advance(60); p.up(1, 25, 20); // less than 0.8 keys
  p.down(2, A, 0, 0); advance(900); p.move(2, 40, 10); p.up(2, 40, 10);
  assert.deepEqual(out, ['key KeyA', 'key KeyA']);
  out.length = 0;
  p.down(3, A, 0, 0); advance(40); p.move(3, 70, 0); advance(20); p.up(3, 75, 0);
  assert.deepEqual(out, ['swipe start', 'swipe cancel', 'key KeyA']);
});

test('two fingers typing never swipe; a second finger ends a swipe', () => {
  const { p, out, advance } = pad();
  p.down(1, A, 0, 0); advance(50); p.down(2, B, 300, 0); p.move(1, 90, 0); p.move(2, 400, 0); advance(100); p.up(1, 90, 0); p.up(2, 400, 0);
  assert.deepEqual(out, ['key KeyA', 'key KeyB']);
  out.length = 0;
  p.down(1, A, 0, 0); advance(50); p.move(1, 90, 0); advance(30); p.down(2, B, 300, 0); p.up(1, 90, 0); p.up(2, 300, 0);
  assert.deepEqual(out, ['swipe start', 'swipe cancel', 'key KeyA', 'key KeyB']); // early: an ordinary key again
  out.length = 0;
  p.down(1, A, 0, 0); advance(50); p.move(1, 90, 0); advance(200); p.down(2, B, 300, 0); p.move(1, 200, 0); p.up(1, 200, 0); p.up(2, 300, 0);
  assert.deepEqual(out, ['swipe start', 'swipe cancel', 'key KeyB']); // late: the swipe is dropped
});

test('G2: three fingers are still the gesture, also when the first one had moved', () => {
  const { p, out, advance } = pad();
  p.down(1, A, 0, 0); advance(30); p.move(1, 60, 0); advance(20); p.down(2, B, 100, 0); advance(20); p.down(3, A, 200, 0);
  assert.deepEqual(out, ['swipe start', 'swipe cancel', 'gesture 1,2,3']);
  // the trackpad has those fingers now and their lift is not reported here; the next finger alone may swipe
  assert.equal(p.size(), 0);
  out.length = 0;
  p.down(4, A, 0, 0); p.move(4, 100, 0); advance(150); p.up(4, 200, 0);
  assert.deepEqual(out, ['swipe start', 'swipe end']);
});

test('Space, Backspace, modifiers and a stopped pad do not swipe; a cancelled finger sends nothing', () => {
  const { p, out, advance } = pad();
  for (const k of [SPACE, BS, SHIFT]) { p.down(1, k, 0, 0); p.move(1, 200, 0); advance(150); p.up(1, 200, 0); }
  assert.deepEqual(out, ['key Space', 'key Backspace', 'key ShiftLeft']);
  const s = pad(() => false);
  s.p.down(1, A, 0, 0); s.p.move(1, 200, 0); s.advance(150); s.p.up(1, 200, 0);
  assert.deepEqual(s.out, ['key KeyA']);
  out.length = 0;
  p.down(1, A, 0, 0); p.move(1, 200, 0); p.cancel(1);
  assert.deepEqual(out, ['swipe start', 'swipe cancel']);
});
