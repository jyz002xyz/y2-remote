// Unit tests for the shortcut buttons made by the person (web/shortcuts.js).
// Run: node --test web/test/shortcuts.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const S = require('../shortcuts.js');
const SK = require('../softkeys.js');

const none = { linux: [], windows: [], macos: [] };

test('modifiers and a key: in the order they are pressed in, whatever the order they were chosen in', () => {
  assert.deepEqual(S.make(['ShiftLeft', 'ControlLeft'], 'KeyT'), ['ControlLeft', 'ShiftLeft', 'KeyT']);
  assert.deepEqual(S.make([], 'F5'), ['F5']);
  assert.deepEqual(S.make(['MetaLeft'], ''), ['MetaLeft']);
  assert.equal(S.make([], ''), null);
  assert.equal(S.make(['ControlLeft'], 'Quote'), null); // not in the list: differs by layout
  assert.equal(S.make(['ControlLeft'], 'ControlLeft'), null);
});

test('the label uses the names of the host', () => {
  const mods = (os) => SK.keySet(os, 'us').mods;
  assert.equal(S.label(['ControlLeft', 'AltLeft', 'KeyT'], mods('linux')), 'Ctrl+Alt+T');
  assert.equal(S.label(['MetaLeft', 'Digit4'], mods('windows')), 'Win+4');
  assert.equal(S.label(['MetaLeft', 'ShiftLeft', 'ArrowLeft'], mods('macos')), '\u2318+\u21e7+\u2190');
  assert.equal(S.label(['MetaLeft'], mods('linux')), 'Super');
});

test('what the device kept is checked', () => {
  for (const v of [null, undefined, 3, 'x', [], {}, { linux: 'x' }, { linux: 5 }, { linux: [{ codes: { length: 1, 0: 'F5' } }] }, { linux: [null, {}, { codes: [] }, { codes: 'KeyA' }] }, { beos: [{ codes: ['KeyA'] }] }]) {
    assert.deepEqual(S.clean(v), none);
  }
  const good = { codes: ['ControlLeft', 'KeyC'], name: 'Copy' };
  assert.deepEqual(S.clean({ linux: [good, { codes: ['KeyA', 'KeyB'] }, { codes: ['ControlLeft', 'Evil'] },
    { codes: ['ControlLeft', 'ControlLeft', 'KeyC'] }, { codes: ['MetaLeft'], name: 7 }] }).linux, [good, { codes: ['MetaLeft'], name: '' }]);
  assert.equal(S.clean({ macos: Array(20).fill(good) }).macos.length, S.MAX);
});

test('names are short and on one line', () => {
  assert.equal(S.cleanName('  a\nb\u0007 '), 'a b');
  assert.equal(S.cleanName('😀'.repeat(20)), '😀'.repeat(S.NAME_MAX));
});

test('the examples are valid, and every key can be sent', () => {
  for (const [os, list] of Object.entries(S.EXAMPLES)) {
    const kept = list.map(([, codes]) => ({ codes, name: '' }));
    assert.deepEqual(S.clean({ [os]: kept })[os], kept, os);
  }
  for (const c of S.KEYS) assert.match(c, /^[A-Z][A-Za-z0-9]{0,31}$/); // as the gateway checks a code
  assert.equal(new Set(S.KEYS).size, S.KEYS.length);
});
