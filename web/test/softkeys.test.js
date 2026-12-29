// Unit tests for web/softkeys.js (the key row). Run: node --test web/test/softkeys.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const SK = require('../softkeys.js');
const K = require('../keyinput.js');

const label = (l) => (typeof l === 'string' ? l : l.key);
const fmt = (evs) => evs.map((e) => `${e.code}${e.down ? '+' : '-'}${e.mods}`).join(' ');

function clock() {
  let t = 1000;
  const now = () => t;
  now.advance = (ms) => { t += ms; };
  return now;
}

test('labels and codes per host OS', () => {
  const w = SK.keySet('windows', 'jp');
  assert.equal(w.os, 'windows');
  assert.deepEqual(w.mods.map((m) => `${m.label}:${m.code}`), ['Ctrl:ControlLeft', 'Win:MetaLeft', 'Alt:AltLeft', 'Shift:ShiftLeft']);
  const ime = w.pages[0].find((k) => k.id === 'ime');
  assert.equal(ime.code, 'Backquote');
  assert.equal(label(ime.label), 'Hankaku/Zenkaku');
  assert.deepEqual(SK.keySet('windows', 'us').pages[0].find((k) => k.id === 'ime').combo, ['AltLeft', 'Backquote']);

  for (const p of ['linux-wayland', 'linux-x11', 'mock', '']) {
    const l = SK.keySet(p, 'jp');
    assert.equal(l.os, 'linux', p);
    assert.deepEqual(l.mods.map((m) => m.label), ['Ctrl', 'Super', 'Alt', 'Shift']);
    assert.deepEqual(l.pages[0].find((k) => k.id === 'ime').combo, ['MetaLeft', 'Space']);
  }

  const m = SK.keySet('macos', 'us');
  assert.deepEqual(m.mods.map((x) => `${x.label}:${x.code}`), ['\u2303:ControlLeft', '\u2325:AltLeft', '\u2318:MetaLeft', '\u21e7:ShiftLeft']);
  assert.deepEqual(m.pages[0].filter((k) => k.id === 'eisu' || k.id === 'kana').map((k) => k.code), ['Lang2', 'Lang1']);
  assert.equal(m.pages[1].find((k) => k.id === 'del').label, '\u2326');
  assert.equal(m.pages[1].find((k) => k.id === 'ins'), undefined);

  for (const p of ['windows', 'linux-wayland', 'macos']) {
    const s = SK.keySet(p, 'us');
    assert.deepEqual(s.pages[0].slice(0, 6).map((k) => k.code), ['Escape', 'Tab', 'ArrowLeft', 'ArrowDown', 'ArrowUp', 'ArrowRight']);
    const codes = s.pages[1].map((k) => k.code);
    for (const c of ['Home', 'End', 'PageUp', 'PageDown', 'Delete', 'F1', 'F5', 'F12']) assert.ok(codes.includes(c), `${p} ${c}`);
    // every code is one the helpers know (W3C KeyboardEvent.code); no Ctrl+Alt+Delete key
    for (const k of [...s.pages[0], ...s.pages[1]]) {
      for (const c of k.combo || [k.code]) assert.match(c, /^[A-Z][A-Za-z0-9]{0,31}$/);
    }
  }
});

test('one tap: the next key only', () => {
  const s = SK.keySet('linux-wayland', 'us');
  const m = SK.createMods(s.mods, clock());
  assert.deepEqual(m.tap('ctrl'), []);
  assert.equal(m.state('ctrl'), 'once');
  assert.equal(fmt(m.press('KeyC', false)), 'ControlLeft+2 KeyC+2 KeyC-2 ControlLeft-0');
  assert.equal(m.state('ctrl'), 'off');
  assert.equal(fmt(m.press('KeyC', false)), 'KeyC+0 KeyC-0');
});

test('two taps lock (held on the host), a third unlocks', () => {
  const s = SK.keySet('windows', 'us');
  const now = clock();
  const m = SK.createMods(s.mods, now);
  m.tap('alt');
  now.advance(200);
  assert.equal(fmt(m.tap('alt')), 'AltLeft+4');
  assert.equal(m.state('alt'), 'locked');
  // Alt+Tab, Tab: Alt stays down
  assert.equal(fmt(m.press('Tab', false)), 'Tab+4 Tab-4');
  assert.equal(fmt(m.press('Tab', false)), 'Tab+4 Tab-4');
  assert.equal(m.state('alt'), 'locked');
  assert.equal(fmt(m.tap('alt')), 'AltLeft-0');
  assert.equal(m.state('alt'), 'off');
});

test('a second tap after the double-tap time turns it off', () => {
  const now = clock();
  const m = SK.createMods(SK.keySet('windows', 'us').mods, now);
  m.tap('ctrl');
  now.advance(SK.DOUBLE_MS + 1);
  assert.deepEqual(m.tap('ctrl'), []);
  assert.equal(m.state('ctrl'), 'off');
});

test('long press sends the modifier alone', () => {
  const now = clock();
  const m = SK.createMods(SK.keySet('windows', 'us').mods, now);
  assert.equal(fmt(m.alone('meta')), 'MetaLeft+8 MetaLeft-0');
  m.tap('meta');
  assert.equal(fmt(m.alone('meta')), 'MetaLeft+8 MetaLeft-0');
  assert.equal(m.state('meta'), 'off');
  m.tap('meta');
  now.advance(100);
  m.tap('meta'); // locked: down already
  assert.equal(fmt(m.alone('meta')), 'MetaLeft-0');
});

test('characters from the iOS keyboard become keys on the host layout, with Shift when needed', () => {
  const m = SK.createMods(SK.keySet('linux-wayland', 'jp').mods, clock());
  m.tap('ctrl');
  const k = SK.charKey('c', 'jp', K.charToKey);
  assert.deepEqual(k, { code: 'KeyC', shift: false });
  assert.equal(fmt(m.press(k.code, k.shift)), 'ControlLeft+2 KeyC+2 KeyC-2 ControlLeft-0');
  // "+" on jp is Shift+Semicolon
  m.tap('ctrl');
  const plus = SK.charKey('+', 'jp', K.charToKey);
  assert.equal(fmt(m.press(plus.code, plus.shift)), 'ControlLeft+2 ShiftLeft+3 Semicolon+3 Semicolon-3 ShiftLeft-2 ControlLeft-0');
  // Shift already on: not pressed twice
  m.tap('shift');
  assert.equal(fmt(m.press(plus.code, plus.shift)), 'ShiftLeft+1 Semicolon+1 Semicolon-1 ShiftLeft-0');
  // kana, several characters, empty: not combinable
  assert.equal(SK.charKey('\u3042', 'jp', K.charToKey), null);
  assert.equal(SK.charKey('ab', 'jp', K.charToKey), null);
  assert.equal(SK.charKey('', 'jp', K.charToKey), null);
});

test('combination keys of the row, with modifiers that are on', () => {
  const m = SK.createMods(SK.keySet('windows', 'us').mods, clock());
  assert.equal(fmt(m.combo(['AltLeft', 'Backquote'])), 'AltLeft+4 Backquote+4 Backquote-4 AltLeft-0');
  m.tap('shift');
  assert.equal(fmt(m.combo(['MetaLeft', 'Space'])), 'ShiftLeft+1 MetaLeft+9 Space+9 Space-9 MetaLeft-1 ShiftLeft-0');
  assert.equal(m.state('shift'), 'off');
  // only a modifier, and it is locked: released, also in the row
  m.tap('shift'); m.tap('shift');
  assert.equal(m.state('shift'), 'locked');
  assert.equal(fmt(m.combo(['ShiftLeft'])), 'ShiftLeft-0');
  assert.deepEqual([m.state('shift'), m.heldBits()], ['off', 0]);
});

test('a physical key keeps the once modifiers down until it is released', () => {
  const m = SK.createMods(SK.keySet('linux-wayland', 'us').mods, clock());
  m.tap('ctrl');
  assert.equal(fmt(m.keyDown('KeyL')), 'ControlLeft+2 KeyL+2');
  assert.equal(m.state('ctrl'), 'off');
  assert.equal(m.pendingCode(), 'KeyL');
  assert.equal(fmt(m.keyDown('KeyL')), 'KeyL+2'); // auto-repeat
  assert.equal(fmt(m.keyUp('KeyL')), 'KeyL-2 ControlLeft-0');
  assert.equal(m.pendingCode(), null);
  assert.equal(fmt(m.keyUp('KeyL')), 'KeyL-0');
});

test('clear forgets everything (release_all released it on the host)', () => {
  const now = clock();
  const m = SK.createMods(SK.keySet('windows', 'us').mods, now);
  m.tap('ctrl');
  m.tap('alt');
  now.advance(50);
  m.tap('alt');
  assert.equal(m.heldBits(), 4);
  assert.equal(m.clear(), true);
  assert.equal(m.active(), false);
  assert.equal(m.heldBits(), 0);
  assert.equal(m.clear(), false);
  assert.equal(fmt(m.press('KeyA', false)), 'KeyA+0 KeyA-0');
});

test('dropOnce turns off only the once modifiers', () => {
  const now = clock();
  const m = SK.createMods(SK.keySet('windows', 'us').mods, now);
  m.tap('alt');
  now.advance(50);
  m.tap('alt');
  m.tap('ctrl');
  assert.equal(m.dropOnce(), true);
  assert.equal(m.state('ctrl'), 'off');
  assert.equal(m.state('alt'), 'locked');
  assert.equal(m.dropOnce(), false);
});
