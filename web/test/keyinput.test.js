// web/keyinput.js（キー入力として送る欄）の単体テスト。実行: node --test web/test/*.test.js
// このディレクトリはゲートウェイの配信対象ではない（配信するファイルは server.go の表で決まる）。
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const K = require('../keyinput.js');

const PRINTABLE = Array.from({ length: 0x7f - 0x20 }, (_, i) => String.fromCharCode(0x20 + i)); // 空白〜~

test('英字・数字', () => {
  assert.deepEqual(K.charToKey('a', 'jp'), { code: 'KeyA', shift: false });
  assert.deepEqual(K.charToKey('Z', 'jp'), { code: 'KeyZ', shift: true });
  assert.deepEqual(K.charToKey('0', 'jp'), { code: 'Digit0', shift: false });
  assert.deepEqual(K.charToKey('7', 'jp'), { code: 'Digit7', shift: false });
});

test('日本語配列の記号（US 配列と位置が違うもの、Shift が要るもの）', () => {
  const cases = {
    '@': ['BracketLeft', false], '"': ['Digit2', true], "'": ['Digit7', true], '(': ['Digit8', true],
    ':': ['Quote', false], '*': ['Quote', true], ';': ['Semicolon', false], '+': ['Semicolon', true],
    '=': ['Minus', true], '^': ['Equal', false], '~': ['Equal', true], '[': ['BracketRight', false],
    ']': ['Backslash', false], '}': ['Backslash', true], '\\': ['IntlRo', false], '_': ['IntlRo', true],
    '|': ['IntlYen', true], '`': ['BracketLeft', true], '?': ['Slash', true], ' ': ['Space', false],
  };
  for (const [ch, [code, shift]] of Object.entries(cases)) {
    assert.deepEqual(K.charToKey(ch, 'jp'), { code, shift }, `文字 ${JSON.stringify(ch)}`);
  }
  // US 配列では違う位置になる（表を取り違えていないこと）
  assert.deepEqual(K.charToKey('@', 'us'), { code: 'Digit2', shift: true });
  assert.deepEqual(K.charToKey('"', 'us'), { code: 'Quote', shift: true });
});

test('印字可能な ASCII はすべて日本語配列で入力できる', () => {
  for (const ch of PRINTABLE) assert.ok(K.charToKey(ch, 'jp'), `文字 ${JSON.stringify(ch)} が入力できない`);
  for (const ch of PRINTABLE) assert.ok(K.charToKey(ch, 'us'), `US 配列: 文字 ${JSON.stringify(ch)}`);
});

test('使う code はすべて helper-linux の対応表（keymap.go）にある', () => {
  const src = fs.readFileSync(path.join(__dirname, '../../helper-linux/internal/keymap/keymap.go'), 'utf8');
  const known = new Set([...src.matchAll(/"([A-Za-z0-9]+)":\s*\d+/g)].map((m) => m[1]));
  for (const layout of ['jp', 'us']) {
    for (const ch of PRINTABLE) {
      const k = K.charToKey(ch, layout);
      assert.ok(known.has(k.code), `${layout}: ${JSON.stringify(ch)} の code ${k.code} が keymap.go にない`);
    }
  }
  assert.ok(known.has('ShiftLeft') && known.has('Enter'));
});

// ホストの xkb の定義（/usr/share/X11/xkb/symbols/jp）と突き合わせる（ファイルがなければ飛ばす）
test('ホストの xkb の jp（common と 106）と一致する', (t) => {
  const file = '/usr/share/X11/xkb/symbols/jp';
  if (!fs.existsSync(file)) return t.skip('xkb の定義がない');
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
  const xkb = {}; // 文字 → [{ code, shift }]（同じ文字が複数のキーにあることがある）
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
  assert.ok(Object.keys(xkb).length > 30, 'xkb の定義を読めない');
  for (const ch of Object.keys(K.SYMBOLS.jp)) {
    if (ch === ' ') continue;
    const got = K.charToKey(ch, 'jp');
    assert.ok((xkb[ch] || []).some((k) => k.code === got.code && k.shift === got.shift),
      `${JSON.stringify(ch)}：表は ${got.code}${got.shift ? '+Shift' : ''}、xkb は ${JSON.stringify(xkb[ch])}`);
  }
});

test('入力できない文字があれば、何も変換せず個数だけを返す', () => {
  for (const [s, bad] of [['abcぢ', 'ぢ'], ['€uro', '€'], ['x¥', '¥'], ['tab\t', '\t'], ['nl\n', '\n'],
    ['😀', '😀'], ['ａ', 'ａ'], ['é', 'é']]) {
    const r = K.toKeys(s, 'jp');
    assert.equal(r.ok, false, JSON.stringify(s));
    assert.deepEqual(Object.keys(r).sort(), ['invalid', 'ok'], '個数だけを返す（文字や位置を返さない）');
    assert.equal(r.invalid, 1);
    assert.ok(!JSON.stringify(r).includes(bad) && !String(r.invalid).includes(bad));
  }
  assert.equal(K.toKeys('あい', 'jp').invalid, 2);
  assert.equal(K.toKeys('a'.repeat(K.MAX_CHARS + 1), 'jp').tooLong, true);
  assert.equal(K.toKeys('a'.repeat(K.MAX_CHARS), 'jp').ok, true);
  assert.throws(() => K.toKeys('a', 'fr'));
});

test('キー入力の列：Shift で囲み、押下と解放が対になり、Enter を付けられる', () => {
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
  // すべての印字可能な ASCII で、押下と解放が釣り合う（押しっぱなしが残らない）
  const all = K.keyEvents(K.toKeys(PRINTABLE.join(''), 'jp').keys, true);
  const held = new Set();
  for (const e of all) {
    if (e.down) { assert.ok(!held.has(e.code)); held.add(e.code); } else { assert.ok(held.delete(e.code)); }
  }
  assert.equal(held.size, 0);
});

// console のすべての出力を記録する（内容がログに出ないことの確認）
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

test('送信：KEY だけを送り、送信の後に欄を消去し、内容をログ・表示に出さない', async () => {
  const secret = 'Pa55:w@rd_~';
  const field = { value: secret };
  const sent = [];
  let clearedBeforeSend = null;
  const { r, out } = await captureConsole(() => K.submit(field, true, (e) => {
    if (clearedBeforeSend === null) clearedBeforeSend = field.value === '';
    sent.push(e);
    return true;
  }, { layout: 'jp', wait: noWait }));
  assert.equal(field.value, '', '欄が消去される');
  assert.equal(clearedBeforeSend, true, '最初の KEY を送る前に消去済み');
  assert.equal(r.kind, 'ok');
  assert.deepEqual(sent, K.keyEvents(K.toKeys(secret, 'jp').keys, true));
  for (const e of sent) {
    assert.deepEqual(Object.keys(e).sort(), ['code', 'down', 'mods'], 'src や text を含まない');
  }
  assert.equal(out.length, 0, 'console に何も出さない');
  assert.ok(!r.message.includes(secret) && !/[Pw@_~]/.test(r.message.replace(/Enter/, '')), '表示に内容を含まない');
  assert.match(r.message, /11 文字/);
});

test('送信：入力できない文字があれば、何も送らずに欄を消去し、文字を表示しない', async () => {
  const field = { value: 'xyzぢ€' };
  let n = 0;
  const { r, out } = await captureConsole(() => K.submit(field, true, () => { n++; return true; }, { wait: noWait }));
  assert.equal(n, 0, '何も送らない');
  assert.equal(field.value, '');
  assert.equal(r.kind, 'bad');
  assert.match(r.message, /入力できない文字が 2 文字/);
  assert.ok(!/[xyzぢ€]/.test(r.message), '表示に文字を含まない');
  assert.equal(out.length, 0);
});

test('送信：空なら何も送らない。途中で送れなくなれば中止を返す', async () => {
  let n = 0;
  const empty = await K.submit({ value: '' }, true, () => { n++; return true; }, { wait: noWait });
  assert.equal(n, 0);
  assert.equal(empty.kind, 'warn');
  const field = { value: 'abcd' };
  n = 0;
  const r = await K.submit(field, false, () => ++n <= 3, { wait: noWait });
  assert.equal(r.aborted, true);
  assert.equal(n, 4, '送れなかった後は続けない');
  assert.equal(field.value, '');
});

test('送信：KEY の間に間隔を空ける（ゲートウェイのレート制限を超えない）', async () => {
  let waits = 0;
  const sent = [];
  await K.submit({ value: 'Ab' }, true, (e) => { sent.push(e); return true; }, { wait: () => { waits++; return Promise.resolve(); } });
  assert.equal(waits, sent.length - 1);
  // 既定の間隔なら、押下は毎秒 100 を超えない（最悪でも 2 イベントに 1 回が押下）
  assert.ok(1000 / (K.INTERVAL_MS * 2) < 100);
});

// src は経路の名前（最初のキーは 'keyfield.start'、残りは 'keyfield'）だけ。ゲートウェイは送信の回数だけを数える
// （2026-12-18）。それ以外の src・TEXT は付けない
test('app.js の欄は KEY だけを送り、src は keyfield.start と keyfield だけ', () => {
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

test('ホストのキー配列の既定は us で、setHostLayout で変えられる', () => {
  assert.equal(K.hostLayout(), 'us');
  assert.deepEqual(K.toKeys('@').keys, [{ code: 'Digit2', shift: true }]);
  K.setHostLayout('jp');
  assert.equal(K.hostLayout(), 'jp');
  assert.deepEqual(K.toKeys('@').keys, [{ code: 'BracketLeft', shift: false }]);
  assert.throws(() => K.setHostLayout('fr'));
  assert.equal(K.hostLayout(), 'jp');
  K.setHostLayout('us');
});
