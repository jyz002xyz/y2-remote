// Unit tests for web/keyinput.js (the field sent as keystrokes). Run: node --test web/test/*.test.js
// This directory is not served by the gateway (the served files are fixed by the table in server.go).
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const K = require('../keyinput.js');

const PRINTABLE = Array.from({ length: 0x7f - 0x20 }, (_, i) => String.fromCharCode(0x20 + i)); // space to ~

// Japanese characters used as test data (written as escapes so that the source has no Japanese characters)
const HIRAGANA_DI = '\u3062';        // hiragana "di"
const HIRAGANA_A_I = '\u3042\u3044'; // hiragana "a", "i"
const FULLWIDTH_A = '\uff41';        // fullwidth Latin "a"

test('letters and digits', () => {
  assert.deepEqual(K.charToKey('a', 'jp'), { code: 'KeyA', shift: false });
  assert.deepEqual(K.charToKey('Z', 'jp'), { code: 'KeyZ', shift: true });
  assert.deepEqual(K.charToKey('0', 'jp'), { code: 'Digit0', shift: false });
  assert.deepEqual(K.charToKey('7', 'jp'), { code: 'Digit7', shift: false });
});

test('symbols on the Japanese layout (positions that differ from US, and those that need Shift)', () => {
  const cases = {
    '@': ['BracketLeft', false], '"': ['Digit2', true], "'": ['Digit7', true], '(': ['Digit8', true],
    ':': ['Quote', false], '*': ['Quote', true], ';': ['Semicolon', false], '+': ['Semicolon', true],
    '=': ['Minus', true], '^': ['Equal', false], '~': ['Equal', true], '[': ['BracketRight', false],
    ']': ['Backslash', false], '}': ['Backslash', true], '\\': ['IntlRo', false], '_': ['IntlRo', true],
    '|': ['IntlYen', true], '`': ['BracketLeft', true], '?': ['Slash', true], ' ': ['Space', false],
  };
  for (const [ch, [code, shift]] of Object.entries(cases)) {
    assert.deepEqual(K.charToKey(ch, 'jp'), { code, shift }, `character ${JSON.stringify(ch)}`);
  }
  // On the US layout they are at different positions (the tables are not mixed up)
  assert.deepEqual(K.charToKey('@', 'us'), { code: 'Digit2', shift: true });
  assert.deepEqual(K.charToKey('"', 'us'), { code: 'Quote', shift: true });
});

test('every printable ASCII character can be typed on the Japanese layout', () => {
  for (const ch of PRINTABLE) assert.ok(K.charToKey(ch, 'jp'), `character ${JSON.stringify(ch)} cannot be typed`);
  for (const ch of PRINTABLE) assert.ok(K.charToKey(ch, 'us'), `US layout: character ${JSON.stringify(ch)}`);
});

test('every code used is in the helper-linux table (keymap.go)', () => {
  const src = fs.readFileSync(path.join(__dirname, '../../helper-linux/internal/keymap/keymap.go'), 'utf8');
  const known = new Set([...src.matchAll(/"([A-Za-z0-9]+)":\s*\d+/g)].map((m) => m[1]));
  for (const layout of ['jp', 'us']) {
    for (const ch of PRINTABLE) {
      const k = K.charToKey(ch, layout);
      assert.ok(known.has(k.code), `${layout}: code ${k.code} of ${JSON.stringify(ch)} is not in keymap.go`);
    }
  }
  assert.ok(known.has('ShiftLeft') && known.has('Enter'));
});

// Compare with the host's xkb definition (/usr/share/X11/xkb/symbols/jp) (skipped when the file does not exist)
test('matches the host xkb jp layout (common and 106)', (t) => {
  const file = '/usr/share/X11/xkb/symbols/jp';
  if (!fs.existsSync(file)) return t.skip('no xkb definition');
  const text = fs.readFileSync(file, 'utf8');
  const section = (name) => {
    const m = text.match(new RegExp(`xkb_symbols "${name}" \\{([\\s\\S]*?)\\n\\};`));
    return m ? m[1] : '';
  };
  const keysym = {
    exclam: '!', quotedbl: '"', numbersign: '#', dollar: '$', percent: '%', ampersand: '&', apostrophe: "'",
    parenleft: '(', parenright: ')', minus: '-', equal: '=', asciicircum: '^', asciitilde: '~', at: '@', grave: '`',
    bracketleft: '[', braceleft: '{', bracketright: ']', braceright: '}', semicolon: ';', plus: '+', colon: ':',
    asterisk: '*', comma: ',', less: '<', period: '.', greater: '>', slash: '/', question: '?', backslash: '\\',
    underscore: '_', bar: '|',
  };
  const xkbToCode = {
    AE11: 'Minus', AE12: 'Equal', AE13: 'IntlYen', AD11: 'BracketLeft', AD12: 'BracketRight', AC10: 'Semicolon',
    AC11: 'Quote', AC12: 'Backslash', AB08: 'Comma', AB09: 'Period', AB10: 'Slash', AB11: 'IntlRo',
  };
  for (let i = 1; i <= 10; i++) xkbToCode['AE' + String(i).padStart(2, '0')] = 'Digit' + (i % 10);
  const xkb = {}; // character -> [{ code, shift }] (the same character can be on several keys)
  for (const body of [section('common'), section('106')]) {
    for (const m of body.matchAll(/key <(\w+)>\s*\{\s*\[\s*([\w]+)\s*(?:,\s*([\w]+))?\s*\]/g)) {
      const code = xkbToCode[m[1]];
      if (!code) continue;
      [[m[2], false], [m[3], true]].forEach(([sym, shift]) => {
        const ch = keysym[sym] || (sym && sym.length === 1 ? sym : null);
        if (ch) (xkb[ch] = xkb[ch] || []).push({ code, shift });
      });
    }
  }
  assert.ok(Object.keys(xkb).length > 30, 'cannot read the xkb definition');
  for (const ch of Object.keys(K.SYMBOLS.jp)) {
    if (ch === ' ') continue;
    const got = K.charToKey(ch, 'jp');
    assert.ok((xkb[ch] || []).some((k) => k.code === got.code && k.shift === got.shift),
      `${JSON.stringify(ch)}: table has ${got.code}${got.shift ? '+Shift' : ''}, xkb has ${JSON.stringify(xkb[ch])}`);
  }
});

test('a character that cannot be typed: nothing is converted and only the count is returned', () => {
  for (const [s, bad] of [['abc' + HIRAGANA_DI, HIRAGANA_DI], ['€uro', '€'], ['x¥', '¥'], ['tab\t', '\t'], ['nl\n', '\n'],
    ['😀', '😀'], [FULLWIDTH_A, FULLWIDTH_A], ['é', 'é']]) {
    const r = K.toKeys(s, 'jp');
    assert.equal(r.ok, false, JSON.stringify(s));
    assert.deepEqual(Object.keys(r).sort(), ['invalid', 'ok'], 'returns only the count (not the characters or positions)');
    assert.equal(r.invalid, 1);
    assert.ok(!JSON.stringify(r).includes(bad) && !String(r.invalid).includes(bad));
  }
  assert.equal(K.toKeys(HIRAGANA_A_I, 'jp').invalid, 2);
  assert.equal(K.toKeys('a'.repeat(K.MAX_CHARS + 1), 'jp').tooLong, true);
  assert.equal(K.toKeys('a'.repeat(K.MAX_CHARS), 'jp').ok, true);
  assert.throws(() => K.toKeys('a', 'fr'));
});

test('key event list: wrapped in Shift, presses and releases pair up, Enter can be added', () => {
  const evs = K.keyEvents(K.toKeys('aB@"', 'jp').keys, true);
  assert.deepEqual(evs, [
    { code: 'KeyA', down: true, mods: 0 }, { code: 'KeyA', down: false, mods: 0 },
    { code: 'ShiftLeft', down: true, mods: 1 }, { code: 'KeyB', down: true, mods: 1 },
    { code: 'KeyB', down: false, mods: 1 }, { code: 'ShiftLeft', down: false, mods: 0 },
    { code: 'BracketLeft', down: true, mods: 0 }, { code: 'BracketLeft', down: false, mods: 0 },
    { code: 'ShiftLeft', down: true, mods: 1 }, { code: 'Digit2', down: true, mods: 1 },
    { code: 'Digit2', down: false, mods: 1 }, { code: 'ShiftLeft', down: false, mods: 0 },
    { code: 'Enter', down: true, mods: 0 }, { code: 'Enter', down: false, mods: 0 },
  ]);
  assert.equal(K.keyEvents(K.toKeys('a', 'jp').keys, false).length, 2);
  // For all printable ASCII, presses and releases balance (nothing stays pressed)
  const all = K.keyEvents(K.toKeys(PRINTABLE.join(''), 'jp').keys, true);
  const held = new Set();
  for (const e of all) {
    if (e.down) { assert.ok(!held.has(e.code)); held.add(e.code); } else { assert.ok(held.delete(e.code)); }
  }
  assert.equal(held.size, 0);
});

// Record all console output (to check that the content never reaches a log)
function captureConsole(fn) {
  const out = [];
  const saved = {};
  for (const k of ['log', 'info', 'warn', 'error', 'debug', 'trace']) {
    saved[k] = console[k];
    console[k] = (...a) => out.push(a.map(String).join(' '));
  }
  return Promise.resolve().then(fn).finally(() => Object.assign(console, saved)).then((r) => ({ r, out }));
}
const noWait = () => Promise.resolve();

test('submit: sends only KEY, clears the field, and shows or logs nothing of the content', async () => {
  const secret = 'Pa55:w@rd_~';
  const field = { value: secret };
  const sent = [];
  let clearedBeforeSend = null;
  const { r, out } = await captureConsole(() => K.submit(field, true, (e) => {
    if (clearedBeforeSend === null) clearedBeforeSend = field.value === '';
    sent.push(e);
    return true;
  }, { layout: 'jp', wait: noWait }));
  assert.equal(field.value, '', 'the field is cleared');
  assert.equal(clearedBeforeSend, true, 'cleared before the first KEY is sent');
  assert.equal(r.kind, 'ok');
  assert.deepEqual(sent, K.keyEvents(K.toKeys(secret, 'jp').keys, true));
  for (const e of sent) {
    assert.deepEqual(Object.keys(e).sort(), ['code', 'down', 'mods'], 'no src or text');
  }
  assert.equal(out.length, 0, 'nothing on the console');
  // The status message carries only the count (its translatable message and its English text)
  assert.deepEqual(r.text, { key: 'Sent {n} characters as keystrokes (plus Enter)', vars: { n: 11 } });
  assert.equal(r.message, 'Sent 11 characters as keystrokes (plus Enter)');
  assert.ok(!r.message.includes(secret) && !JSON.stringify(r.text).includes(secret), 'the message has none of the content');
});

test('submit: with a character that cannot be typed, sends nothing, clears the field, and shows no character', async () => {
  const input = 'xyz' + HIRAGANA_DI + '€';
  const field = { value: input };
  let n = 0;
  const { r, out } = await captureConsole(() => K.submit(field, true, () => { n++; return true; }, { wait: noWait }));
  assert.equal(n, 0, 'nothing is sent');
  assert.equal(field.value, '');
  assert.equal(r.kind, 'bad');
  assert.deepEqual(r.text, { key: 'Not sent: {n} characters cannot be typed with the host keyboard layout', vars: { n: 2 } });
  assert.equal(r.message, 'Not sent: 2 characters cannot be typed with the host keyboard layout');
  assert.ok(![HIRAGANA_DI, '€', 'xyz'].some((c) => r.message.includes(c) || JSON.stringify(r.text).includes(c)),
    'the message shows no character of the input');
  assert.equal(out.length, 0);
});

test('submit: nothing is sent when empty; an abort is returned when sending stops part way', async () => {
  let n = 0;
  const empty = await K.submit({ value: '' }, true, () => { n++; return true; }, { wait: noWait });
  assert.equal(n, 0);
  assert.equal(empty.kind, 'warn');
  const field = { value: 'abcd' };
  n = 0;
  const r = await K.submit(field, false, () => ++n <= 3, { wait: noWait });
  assert.equal(r.aborted, true);
  assert.equal(n, 4, 'does not continue after a send failed');
  assert.equal(field.value, '');
});

test('submit: waits between KEYs (stays under the gateway rate limit)', async () => {
  let waits = 0;
  const sent = [];
  await K.submit({ value: 'Ab' }, true, (e) => { sent.push(e); return true; }, { wait: () => { waits++; return Promise.resolve(); } });
  assert.equal(waits, sent.length - 1);
  // With the default interval, presses stay under 100 per second (at worst every second event is a press)
  assert.ok(1000 / (K.INTERVAL_MS * 2) < 100);
});

// src is only the path name ('keyfield.start' for the first key, 'keyfield' for the rest). The gateway counts only the
// number of submissions (2026-12-18). No other src and no TEXT are attached
test('the app.js field sends only KEY, with src keyfield.start and keyfield only', () => {
  const src = fs.readFileSync(path.join(__dirname, '../app.js'), 'utf8');
  const i = src.indexOf("kf.form.addEventListener('submit'");
  assert.ok(i > 0);
  const block = src.slice(i, src.indexOf('\n  });', i));
  const call = "sendInput({ t: 'key', code: k.code, down: k.down, mods: k.mods, src: first ? 'keyfield.start' : 'keyfield' })";
  assert.ok(block.includes(call));
  const rest = block.replace(call, '').replace("console.log('SELFTEST keyfield ' + r.kind)", '');
  assert.ok(!/t: 'text'|sendText|src|kf\.input\.value\)|console\.log\([^)]*input/.test(rest));
  const html = fs.readFileSync(path.join(__dirname, '../index.html'), 'utf8');
  assert.match(html, /id="kf-input" type="password"/);
});

test('the host keyboard layout defaults to us and can be changed with setHostLayout', () => {
  assert.equal(K.hostLayout(), 'us');
  assert.deepEqual(K.toKeys('@').keys, [{ code: 'Digit2', shift: true }]);
  K.setHostLayout('jp');
  assert.equal(K.hostLayout(), 'jp');
  assert.deepEqual(K.toKeys('@').keys, [{ code: 'BracketLeft', shift: false }]);
  assert.throws(() => K.setHostLayout('fr'));
  assert.equal(K.hostLayout(), 'jp');
  K.setHostLayout('us');
});

// The symbols of the key input field on both layouts, written out independently of the table in keyinput.js
// (xkb us and xkb jp(common); [code, Shift])
const SYMBOL_TABLE = {
  us: {
    '@': ['Digit2', true], '"': ['Quote', true], ':': ['Semicolon', true], ';': ['Semicolon', false],
    '_': ['Minus', true], '^': ['Digit6', true], '~': ['Backquote', true], '`': ['Backquote', false],
    '[': ['BracketLeft', false], ']': ['BracketRight', false], '{': ['BracketLeft', true], '}': ['BracketRight', true],
    '|': ['Backslash', true], '\\': ['Backslash', false], "'": ['Quote', false], '+': ['Equal', true],
    '*': ['Digit8', true], '=': ['Equal', false], '-': ['Minus', false], '!': ['Digit1', true],
    '#': ['Digit3', true], '$': ['Digit4', true], '%': ['Digit5', true], '&': ['Digit7', true],
    '(': ['Digit9', true], ')': ['Digit0', true], '<': ['Comma', true], '>': ['Period', true],
    '?': ['Slash', true], '/': ['Slash', false],
  },
  jp: {
    '@': ['BracketLeft', false], '"': ['Digit2', true], ':': ['Quote', false], ';': ['Semicolon', false],
    '_': ['IntlRo', true], '^': ['Equal', false], '~': ['Equal', true], '`': ['BracketLeft', true],
    '[': ['BracketRight', false], ']': ['Backslash', false], '{': ['BracketRight', true], '}': ['Backslash', true],
    '|': ['IntlYen', true], '\\': ['IntlRo', false], "'": ['Digit7', true], '+': ['Semicolon', true],
    '*': ['Quote', true], '=': ['Minus', true], '-': ['Minus', false], '!': ['Digit1', true],
    '#': ['Digit3', true], '$': ['Digit4', true], '%': ['Digit5', true], '&': ['Digit6', true],
    '(': ['Digit8', true], ')': ['Digit9', true], '<': ['Comma', true], '>': ['Period', true],
    '?': ['Slash', true], '/': ['Slash', false],
  },
};

test('key input field: the symbols @ " : ; _ ^ ~ ` [ ] { } | \\ \' + * = - ! # $ % & ( ) < > ? / on US and JIS', () => {
  const wanted = '@":;_^~`[]{}|\\\'+*=-!#$%&()<>?/';
  for (const layout of ['us', 'jp']) {
    assert.equal(Object.keys(SYMBOL_TABLE[layout]).length, [...wanted].length);
    for (const ch of wanted) {
      const [code, shift] = SYMBOL_TABLE[layout][ch];
      assert.deepEqual(K.charToKey(ch, layout), { code, shift }, `${layout}: ${JSON.stringify(ch)}`);
      // and as KEY events: Shift wraps the key when needed
      const evs = K.keyEvents([{ code, shift }]);
      assert.deepEqual(evs.map((e) => e.code), shift ? ['ShiftLeft', code, code, 'ShiftLeft'] : [code, code]);
    }
  }
  // The symptom of 2026-12-19: "@" with host-layout us is Shift+Digit2, which is '"' on a JIS host
  assert.equal(SYMBOL_TABLE.jp['"'].join(), K.charToKey('@', 'us').code + ',true');
});

// Keys or characters on the remote screen (keyAsText; docs/ARCHITECTURE.md "Keys or characters")
const kd = (key, code, mods) => Object.assign({ key, code, shiftKey: false, ctrlKey: false, altKey: false, metaKey: false }, mods);

test('keyAsText: the iPhone software keyboard (symbols arrive with a US position and no Shift) is sent as characters', () => {
  for (const layout of ['jp', 'us']) {
    assert.equal(K.keyAsText(kd('@', 'Digit2'), layout), '@', layout);
    assert.equal(K.keyAsText(kd('"', 'Quote'), layout), '"', layout);
    assert.equal(K.keyAsText(kd(':', 'Semicolon'), layout), ':', layout);
    assert.equal(K.keyAsText(kd('_', 'Minus'), layout), '_', layout);
  }
  // A position that means another character on the JIS host is sent as the character
  for (const ch of ['[', ']', '\\', "'", '=', '`']) {
    const us = K.charToKey(ch, 'us');
    assert.equal(K.keyAsText(kd(ch, us.code, { shiftKey: us.shift }), 'jp'), ch, `JIS host: ${JSON.stringify(ch)}`);
  }
});

test('keyAsText: a physical keyboard with the host\'s layout keeps sending key positions', () => {
  for (const layout of ['jp', 'us']) {
    for (const [ch, [code, shift]] of Object.entries(SYMBOL_TABLE[layout])) {
      assert.equal(K.keyAsText(kd(ch, code, { shiftKey: shift }), layout), null, `${layout}: ${JSON.stringify(ch)}`);
    }
    assert.equal(K.keyAsText(kd('a', 'KeyA'), layout), null);
    assert.equal(K.keyAsText(kd('A', 'KeyA', { shiftKey: true }), layout), null);
    assert.equal(K.keyAsText(kd('7', 'Digit7'), layout), null);
  }
});

test('keyAsText: shortcuts, named keys, the keypad and the space bar stay key positions', () => {
  assert.equal(K.keyAsText(kd('c', 'KeyC', { ctrlKey: true }), 'jp'), null);
  assert.equal(K.keyAsText(kd('v', 'KeyV', { metaKey: true }), 'jp'), null);
  assert.equal(K.keyAsText(kd('@', 'Digit2', { altKey: true }), 'jp'), null);
  for (const [key, code] of [['Enter', 'Enter'], ['ArrowLeft', 'ArrowLeft'], ['Backspace', 'Backspace'], ['F5', 'F5'],
    ['Shift', 'ShiftLeft'], ['Dead', 'BracketLeft'], ['Unidentified', 'KeyA'], ['Tab', 'Tab'], ['Escape', 'Escape']]) {
    assert.equal(K.keyAsText(kd(key, code), 'jp'), null, key);
  }
  assert.equal(K.keyAsText(kd('1', 'Numpad1'), 'jp'), null);
  assert.equal(K.keyAsText(kd('*', 'NumpadMultiply'), 'jp'), null);
  assert.equal(K.keyAsText(kd(' ', 'Space', { shiftKey: true }), 'jp'), null);
});

test('keyAsText: a physical keyboard with another layout sends characters (US keyboard on a JIS host)', () => {
  assert.equal(K.keyAsText(kd('@', 'Digit2', { shiftKey: true }), 'jp'), '@');
  assert.equal(K.keyAsText(kd('"', 'Quote', { shiftKey: true }), 'jp'), '"');
  // JIS keyboard on a US host
  assert.equal(K.keyAsText(kd('@', 'BracketLeft'), 'us'), '@');
  // characters not on the host layout at all (CapsLock-swapped letters, accents)
  assert.equal(K.keyAsText(kd('A', 'KeyA'), 'jp'), 'A');
  assert.equal(K.keyAsText(kd('\u00e9', 'Digit2'), 'jp'), '\u00e9');
});

test('app.js sends a keydown keyAsText chose as TEXT (src keydown.text) and does not send its release', () => {
  const src = fs.readFileSync(path.join(__dirname, '../app.js'), 'utf8');
  const i = src.indexOf('function onKey(');
  const body = src.slice(i, src.indexOf('sink.addEventListener(\'keydown\'', i));
  assert.match(body, /keyAsText\(ev\)/);
  assert.match(body, /sendText\(ch, 'keydown\.text'\)/);
  // the text path comes before the KEY path, and the release check ("its keydown was not sent") stays
  assert.ok(body.indexOf('keyAsText') < body.indexOf('sendKey(ev.code'));
  assert.match(body, /!pressed\.has\(ev\.code\)/);
});

test('the symbol table comes from the generated keychars.js, which matches ipc/keychars/keychars.json', () => {
  const KC = require('../keychars.js');
  assert.equal(K.SYMBOLS, KC.SYMBOLS);
  assert.ok(Object.isFrozen(KC.SYMBOLS) && Object.isFrozen(KC.SYMBOLS.jp));
  const json = JSON.parse(fs.readFileSync(path.join(__dirname, '../../ipc/keychars/keychars.json'), 'utf8'));
  assert.deepEqual(Object.keys(KC.SYMBOLS).sort(), Object.keys(json.layouts).sort());
  for (const [layout, table] of Object.entries(json.layouts)) {
    const want = {};
    for (const [ch, e] of Object.entries(table)) want[ch] = [e.code, e.shift];
    assert.deepEqual({ ...KC.SYMBOLS[layout] }, want, layout);
  }
});

test('secure input scenes: a quiet notice for locked, password and unknown, nothing for normal', () => {
  const I = require('../i18n.js');
  assert.equal(K.sceneNotice('normal'), null);
  assert.equal(K.sceneNotice('bogus'), null);
  assert.equal(K.sceneNotice(undefined), null);
  assert.equal(I.text(K.sceneNotice('password'), true), 'Password field: sent as keystrokes');
  assert.equal(I.text(K.sceneNotice('locked'), true), 'Lock screen: sent as keystrokes');
  assert.equal(I.text(K.sceneNotice('locked', 'linux-wayland'), true), 'Lock screen: sent as keystrokes');
  // The macOS helper does not type on the lock screen (D5)
  assert.equal(I.text(K.sceneNotice('locked', 'macos'), true), 'Lock screen: input cannot be sent (unlock it on the Mac)');
  assert.equal(I.text(K.sceneNotice('password', 'macos'), true), 'Password field: sent as keystrokes');
  // The Windows user helper cannot reach the lock screen or a UAC prompt; the secure desktop helper types there
  assert.equal(I.text(K.sceneNotice('locked', 'windows', false), true), 'Lock screen or administrator prompt: input cannot be sent (use the Windows computer)');
  assert.equal(I.text(K.sceneNotice('locked', 'windows'), true), 'Lock screen or administrator prompt: input cannot be sent (use the Windows computer)');
  assert.equal(I.text(K.sceneNotice('locked', 'windows', true), true), 'Lock screen: sent as keystrokes');
  assert.equal(I.text(K.sceneNotice('unknown'), true), 'Lock state unknown: use the key-input field for passwords');
  assert.equal(I.text(K.sceneNotice('unknown', 'windows', true), true), 'Cannot tell password fields at the moment: use the key-input field for passwords');
  // What was typed is dropped with every change, except to and from "unknown" on Windows
  for (const [from, to, platform, ends] of [
    ['normal', 'normal', 'linux', false], ['normal', 'unknown', 'linux', true], ['locked', 'normal', 'windows', true],
    ['password', 'normal', 'windows', true], ['normal', 'unknown', 'windows', false], ['unknown', 'normal', 'windows', false],
    ['unknown', 'locked', 'windows', true], ['locked', 'unknown', 'windows', true],
  ]) assert.equal(K.sceneEndsTyping(from, to, platform), ends, `${from} ${to} ${platform}`);
  assert.match(I.text(K.refusedNotice(), true), /^This field cannot take these characters .*Japanese keyboard/);
  assert.deepEqual(K.SCENES, ['normal', 'locked', 'password', 'unknown']);
});

test('noVideo: only after NO_VIDEO_MS connected without one decoded frame', () => {
  const K = require('../keyinput.js');
  assert.equal(K.NO_VIDEO_MS, 3000);
  assert.equal(K.noVideo(0, 10000, 0), false); // not connected
  assert.equal(K.noVideo(1000, 3999, 0), false); // not long enough
  assert.equal(K.noVideo(1000, 4000, 0), true);
  assert.equal(K.noVideo(1000, 4000, null), true); // no video report at all
  assert.equal(K.noVideo(1000, 4000, undefined), true);
  assert.equal(K.noVideo(1000, 60000, 1), false); // a frame was decoded
});

test('noVideoNotice: which notice, by the helper state', () => {
  const K = require('../keyinput.js');
  // not long enough, or not connected: nothing yet
  assert.equal(K.noVideoNotice(1000, 2000, 0, 'down', false), null);
  assert.equal(K.noVideoNotice(0, 99999, 0, 'down', false), null);
  // the helper is not connected: said even if a picture came before (it is frozen)
  assert.equal(K.noVideoNotice(1000, 4000, 0, 'down', false), 'helper');
  assert.equal(K.noVideoNotice(1000, 4000, 50, 'down', false), 'helper');
  // the helper is there but no frame
  assert.equal(K.noVideoNotice(1000, 4000, 0, 'up', false), 'screen');
  assert.equal(K.noVideoNotice(1000, 4000, null, 'up', false), 'screen');
  assert.equal(K.noVideoNotice(1000, 4000, 3, 'up', false), null);
  // the helper's state not reported yet
  assert.equal(K.noVideoNotice(1000, 4000, 0, '', false), null);
  // the last scene reported is the lock screen
  assert.equal(K.noVideoNotice(1000, 4000, 0, 'up', false, 'locked'), 'locked');
  assert.equal(K.noVideoNotice(1000, 4000, 3, 'up', false, 'locked'), null);
  assert.equal(K.noVideoNotice(1000, 4000, 0, 'down', false, 'locked'), 'helper');
  // the helper told the reason: said at once, and while the helper is away for a moment
  for (const r of ['permission', 'display_off', 'failed']) {
    assert.equal(K.noVideoNotice(1000, 1001, 0, 'up', false, 'normal', r, 0), r);
    assert.equal(K.noVideoNotice(1000, 1001, null, 'up', false, 'normal', r, 0), r);
    assert.equal(K.noVideoNotice(1000, 9000, 3, 'up', false, 'normal', r, 0), null, 'there is a picture');
    assert.equal(K.noVideoNotice(1000, 9000, 0, 'up', false, 'locked', r, 0), 'locked');
    assert.equal(K.noVideoNotice(1000, 9000, 0, 'down', false, 'normal', r, 8000), r);
    assert.equal(K.noVideoNotice(1000, 8000 + K.HELPER_BACK_MS, 0, 'down', false, 'normal', r, 8000), 'helper');
    assert.equal(K.noVideoNotice(1000, 37999, 0, 'down', false, 'normal', r, 8000), r, 'the longest wait of the gateway');
    assert.equal(K.noVideoNotice(0, 9000, 0, 'up', false, 'normal', r, 0), null, 'not connected');
    assert.equal(K.noVideoNotice(1000, 9000, 0, 'up', 'stopped', 'normal', r, 0), 'stopped');
  }
  assert.equal(K.noVideoNotice(1000, 9000, 0, 'up', false, 'normal', 'something new', 0), 'screen');
  // screen sharing stopped on the host: at once, whatever else holds
  assert.equal(K.noVideoNotice(1000, 1001, 50, 'up', 'stopped'), 'stopped');
  assert.equal(K.noVideoNotice(0, 4000, 0, 'down', 'stopped'), 'stopped');
});

// A picture that is no longer live is covered: on every disconnect, when the helper leaves and when sharing is stopped
// on the host. Only the "Reconnect" button asks the gateway to resume sharing
test('app.js covers an old picture, and only "Reconnect" resumes sharing', () => {
  const src = fs.readFileSync(path.join(__dirname, '../app.js'), 'utf8');
  const part = (from, to) => src.slice(src.indexOf(from), src.indexOf(to, src.indexOf(from)));
  assert.match(part('function teardown(', '// Tell the gateway about a client event'), /coverPicture\(0\)/);
  assert.match(part('function onCaptureClosed(', '// ---------------- Key row'), /coverPicture\(Infinity\)/);
  assert.match(part("SELFTEST helper disconnected", "m.type === 'video_info'"), /coverPicture\(Infinity\)/);
  assert.match(src, /const query = \[reason === 'reconnect' \? 'resume=1' : '', fit\.query\(\)\]/);
  assert.equal(src.match(/resume=1/g).length, 1);
  assert.equal(src.match(/connect\('reconnect'\)/g).length, 1);
  // changing low latency playback connects again only while sharing is not stopped
  assert.match(part("lowlatBox.addEventListener('change'", 'async function startPeer'), /if \(!captureClosed\) reconnectBtn\.click\(\)/);
  const css = fs.readFileSync(path.join(__dirname, '../style.css'), 'utf8');
  assert.match(css, /#video\.covered \{ filter: brightness\(0\); \}/);
});

test('capture_closed: notices for external and repeated, nothing for unknown reasons', () => {
  const I = require('../i18n.js');
  assert.match(I.text(K.captureClosedNotice('external'), true), /someone stopped it there, or the screen was locked/);
  assert.match(I.text(K.captureClosedNotice('external', 'normal'), true), /someone stopped it there, or the screen was locked/);
  assert.match(I.text(K.captureClosedNotice('external', 'locked'), true), /because the computer was locked/);
  assert.match(I.text(K.captureClosedNotice('repeated'), true), /several times in a row/);
  assert.match(I.text(K.captureClosedNotice('repeated', 'locked'), true), /several times in a row/);
  assert.equal(K.captureClosedNotice('other'), null);
  assert.equal(K.captureClosedNotice(undefined), null);
});

// app.js is not loaded in Node: check the wiring of the control messages in its source
test('app.js handles input_scene, secure_input_refused and capture_closed (no automatic reconnect after capture_closed)', () => {
  const src = fs.readFileSync(path.join(__dirname, '../app.js'), 'utf8');
  const on = src.slice(src.indexOf('function onControl('), src.indexOf('// ---------------- Host cursor'));
  assert.match(on, /m\.type === 'input_scene'\) \{\s*showScene\(m\.scene\)/);
  assert.match(on, /m\.type === 'secure_input_refused'\) \{[^}]*refusedNotice\(\)/);
  assert.match(on, /m\.type === 'capture_closed'\) \{\s*onCaptureClosed\(m\.reason\)/);
  // The WebSocket close handler stops before scheduling a reconnect when screen sharing was stopped on the host
  const close = src.slice(src.indexOf('ws.onclose = async'), src.indexOf('reconnecting in 2 s'));
  assert.match(close, /if \(captureClosed\) \{[^}]*return;/);
  assert.match(src, /!idleClosed && !captureClosed\) \{\s*connect\('pageshow'\)/);
  // A lock reported after capture_closed only changes the notice
  const sc = src.slice(src.indexOf('function showScene(s) {'), src.indexOf('function onCaptureClosed('));
  assert.match(sc, /if \(captureClosed && scene === 'locked' && prev !== 'locked'\) \{\s*showCaptureClosed\(/);
  assert.doesNotMatch(sc, /connect\(|reconnectBtn/);
  // "Reconnect" clears it
  const btn = src.slice(src.indexOf("reconnectBtn.addEventListener('click'"));
  assert.match(btn, /captureClosed = null;/);
  // A scene notice never shows typed content: showScene takes only the scene name
  assert.match(src, /function showScene\(s\) \{/);
});

// input_blocked: shown while active, hidden when it ends, on disconnect, when the helper leaves and when the host
// closes screen sharing; the notice is a fixed sentence (nothing from the message is shown)
test('app.js handles input_blocked', () => {
  const src = fs.readFileSync(path.join(__dirname, '../app.js'), 'utf8');
  const on = src.slice(src.indexOf('function onControl('), src.indexOf('// ---------------- Host cursor'));
  assert.match(on, /m\.type === 'input_blocked'\) \{\s*showInputBlocked\(m\.active === true\);\s*\}/);
  assert.match(src.slice(src.indexOf('function teardown('), src.indexOf('clip.detach()')), /showInputBlocked\(false\)/);
  assert.match(src.slice(src.indexOf('function onCaptureClosed('), src.indexOf('captureClosedNotice(reason, scene)')), /showInputBlocked\(false\)/);
  assert.match(src.slice(src.indexOf("SELFTEST helper disconnected"), src.indexOf('resetCursor();', src.indexOf("SELFTEST helper disconnected"))), /showInputBlocked\(false\)/);
  const fn = src.slice(src.indexOf('function showInputBlocked(on) {'), src.indexOf('// ---- Warning before disconnecting'));
  assert.match(fn, /I\.setText\(inputBlockedEl, msg\('A window running as administrator is in front/);
  assert.doesNotMatch(fn, /m\./);
  const html = fs.readFileSync(path.join(__dirname, '../index.html'), 'utf8');
  assert.match(html, /<div id="input-blocked" role="alert" hidden><\/div>/);
});

test('a Mac with a JIS keyboard: the backslash is Option and the Yen key, not the Ro key', () => {
  const S = require('../softkeys.js');
  const label = (platform, layout, code) => {
    const b = S.padKeys(platform, layout, K.SYMBOLS).flat().find((k) => k.code === code);
    return b && [b.label, b.shiftLabel];
  };
  try {
    for (const [platform, layout] of [['windows', 'jp'], ['linux-wayland', 'jp'], ['macos', 'us']]) {
      K.setHostPlatform(platform);
      assert.ok(!K.charToKey('\\', layout).alt, `${platform} ${layout}`);
    }
    K.setHostPlatform('macos');
    assert.deepEqual(K.charToKey('\\', 'jp'), { code: 'IntlYen', shift: false, alt: true });
    assert.deepEqual(K.charToKey('_', 'jp'), { code: 'IntlRo', shift: true });
    assert.deepEqual(K.keyEvents(K.toKeys('\\', 'jp').keys, false), [
      { code: 'AltLeft', down: true, mods: 4 }, { code: 'IntlYen', down: true, mods: 4 },
      { code: 'IntlYen', down: false, mods: 4 }, { code: 'AltLeft', down: false, mods: 0 }]);
    // A PC's JIS keyboard: its Ro key without Shift is meant as a backslash, so the character is sent
    const ro = { key: '\\', code: 'IntlRo', shiftKey: false, ctrlKey: false, altKey: false, metaKey: false };
    assert.equal(K.keyAsText(ro, 'jp'), '\\');
    assert.equal(S.charKey('\\', 'jp', K.charToKey), null);
    assert.deepEqual(label('macos', 'jp', 'IntlRo'), ['_', '_']);
    assert.deepEqual(label('macos', 'jp', 'IntlYen'), ['\u00a5', '|']);
    assert.deepEqual(label('windows', 'jp', 'IntlRo'), ['\\', '_']);
  } finally {
    K.setHostPlatform('');
  }
  const src = fs.readFileSync(path.join(__dirname, '../app.js'), 'utf8');
  assert.match(src, /setHostPlatform\(hostPlatform\)/);
});

test('index.html loads keychars.js before keyinput.js', () => {
  const html = fs.readFileSync(path.join(__dirname, '../index.html'), 'utf8');
  const a = html.indexOf('src="/keychars.js"');
  assert.ok(a > 0 && a < html.indexOf('src="/keyinput.js"'));
});
