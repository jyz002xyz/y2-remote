// Unit tests for the 12-key (flick) layout of the Japanese input (web/flick.js, J2): the direction of a finger, the
// kana of each direction, the cycles of the ゛゜小 key, the kana going into the reading (web/romaji.js), and the
// flick directions reported by the key pad (web/softkeys.js createKeyPad).
// Run: node --test web/test/flick.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const F = require('../flick.js');
const R = require('../romaji.js');
const SK = require('../softkeys.js');

test('direction: below 20 px a tap, else the larger movement', () => {
  assert.equal(F.FLICK_PX, 20);
  assert.equal(F.dir(0, 0), 'c');
  assert.equal(F.dir(19, -19), 'c');
  assert.equal(F.dir(-20, 0), 'l');
  assert.equal(F.dir(25, 3), 'r');
  assert.equal(F.dir(4, -30), 'u');
  assert.equal(F.dir(-10, 40), 'd');
  assert.equal(F.dir(30, 30), 'r'); // a tie: sideways
});

test('the kana of each direction (center, left, up, right, down)', () => {
  assert.deepEqual(['c', 'l', 'u', 'r', 'd'].map((d) => F.charOf('a', d)), ['あ', 'い', 'う', 'え', 'お']);
  assert.equal(F.charOf('na', 'l'), 'に');
  assert.equal(F.charOf('ha', 'd'), 'ほ');
  assert.equal(F.charOf('ya', 'u'), 'ゆ');
  assert.equal(F.charOf('wa', 'u'), 'ん');
  assert.equal(F.charOf('wa', 'r'), 'ー');
  assert.equal(F.charOf('wa', 'd'), ''); // nothing there
  assert.equal(F.charOf('pu', 'c'), '、');
  assert.equal(F.charOf('nope', 'c'), '');
});

test('the 12-key layout: four rows of five, every kana key a flick key', () => {
  const rows = F.rows();
  assert.equal(rows.length, 4);
  for (const r of rows) assert.equal(r.length, 5);
  const keys = rows.flat();
  assert.equal(keys.filter((k) => k.kind === 'kana').length, 11);
  assert.ok(keys.filter((k) => k.kind === 'kana').every((k) => k.flick && k.chars.length === 5));
  for (const code of ['Backspace', 'Space', 'Enter', 'Escape', 'ArrowLeft', 'ArrowRight']) {
    assert.ok(keys.some((k) => k.kind === 'key' && k.code === code), code);
  }
  assert.ok(keys.some((k) => k.kind === 'ja') && keys.some((k) => k.kind === 'layout') && keys.some((k) => k.kind === 'kmod'));
  assert.equal(new Set(keys.map((k) => k.id)).size, keys.length);
});

test('the ゛゜小 key cycles the kana before it', () => {
  const walk = (ch, n) => { const out = [ch]; for (let i = 0; i < n; i++) out.push(F.cycle(out[out.length - 1])); return out.join(''); };
  assert.equal(walk('か', 2), 'かがか');
  assert.equal(walk('は', 3), 'はばぱは');
  assert.equal(walk('つ', 3), 'つっづつ');
  assert.equal(walk('う', 3), 'うぅゔう');
  assert.equal(walk('や', 2), 'やゃや');
  assert.equal(walk('た', 2), 'ただた');
  assert.equal(F.cycle('な'), '');
  assert.equal(F.cycle('ん'), '');
});

test('kana into the reading: put, the ゛゜小 key and Backspace', () => {
  const c = R.createComposer();
  for (const s of ['に', 'ほ', 'ん', 'こ']) c.put(s);
  assert.ok(c.changeLast(F.cycle));
  assert.equal(c.reading(), 'にほんご');
  c.back(); // takes back the change
  assert.equal(c.reading(), 'にほんこ');
  c.back();
  assert.equal(c.reading(), 'にほん');
  assert.equal(c.changeLast(F.cycle), false); // ん has no other form
  // romaji and kana together: pending letters are settled first
  c.input('k');
  c.put('あ');
  assert.equal(c.reading(), 'にほんkあ');
  const d = R.createComposer();
  d.input('n');
  d.put('か');
  assert.equal(d.reading(), 'んか');
  assert.equal(R.createComposer().changeLast(F.cycle), false);
});

test('the key pad reports the direction of a flick key, and only of it', () => {
  const out = [];
  const pad = SK.createKeyPad({ emit: (a) => out.push(a), now: () => 0, setTimer: () => 1, clearTimer: () => {}, dirOf: F.dir });
  const na = F.rows()[1][2];
  assert.equal(na.kana, 'na');
  pad.down(1, na, 100, 100);
  pad.move(1, 110, 100); // not yet
  pad.move(1, 70, 104);  // left
  pad.move(1, 72, 104);  // still left: not reported again
  pad.up(1);
  assert.deepEqual(out.filter((a) => a.t !== 'press'), [{ t: 'flick', key: na, dir: 'l' }, { t: 'key', key: na, dir: 'l' }]);
  // a plain tap: the center
  out.length = 0;
  pad.down(2, na, 0, 0);
  pad.up(2);
  assert.deepEqual(out.filter((a) => a.t === 'key'), [{ t: 'key', key: na, dir: 'c' }]);
  // a key that is not a flick key: no direction
  out.length = 0;
  const enter = F.rows()[2][4];
  pad.down(3, enter, 0, 0);
  pad.move(3, 0, 80);
  pad.up(3);
  assert.deepEqual(out.filter((a) => a.t !== 'press'), [{ t: 'key', key: enter }]);
  // a cancelled finger sends nothing
  out.length = 0;
  pad.down(4, na, 0, 0);
  pad.move(4, 0, -40);
  pad.cancel(4);
  assert.deepEqual(out.filter((a) => a.t === 'key'), []);
});
