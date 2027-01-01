// Unit tests for the keyboard with the places of a Mac's keys and for the key map (web/softkeys.js macKeys, mapKeys).
// Run: node --test web/test/mackeys.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const SK = require('../softkeys.js');
const KC = require('../keychars.js');

const OSES = ['windows', 'linux-wayland', 'macos'];
function each(f) {
  for (const p of OSES) for (const l of ['us', 'jp']) for (const shape of ['us', 'jp']) f(p, l, shape, `${p} ${l}, drawn as ${shape}`);
}
const keys = (p, l, o) => SK.macKeys(p, l, KC.SYMBOLS, o);
const width = (row) => row.reduce((a, k) => a + (k.part === 'bottom' ? 0 : k.w), 0);
// id -> [row, left edge, width]
function places(rows) {
  const out = {};
  rows.forEach((row, r) => {
    let x = 0;
    for (const k of row) { out[k.id] = [r, x, k.w]; if (k.part !== 'top') x += k.w; }
  });
  return out;
}

test('wide: every row fills the width, no id twice, and the letters stand as on a real keyboard', () => {
  each((p, l, shape, name) => {
    for (const page of ['abc', 'fn']) for (const flat of [false, true]) {
      const rows = keys(p, l, { shape, page, flat });
      assert.equal(rows.length, 6);
      rows.slice(1).forEach((row, i) => {
        const enter = i === 2 && shape === 'jp' ? rows[2].at(-1).tall : 0;
        assert.equal(width(row) + enter, SK.PAD_UNITS, `${name} ${page} row ${i + 1}`);
      });
      assert.equal(new Set(rows.flat().map((k) => k.id)).size, rows.flat().length, name);
      const at = places(rows);
      assert.equal(at['k-KeyA'][1] - at['k-KeyQ'][1], 0.25);
      assert.equal(at['k-KeyZ'][1] - at['k-KeyA'][1], 0.5);
      assert.equal(at['k-Digit2'][1] - at['k-KeyQ'][1], 0.5);
      assert.ok(rows[5].find((k) => k.code === 'Space').w >= 2);
    }
  });
});

test('narrow: eleven keys a row, every letter one key wide', () => {
  each((p, l, shape, name) => {
    for (const page of ['abc', 'sym', 'fn']) {
      const rows = keys(p, l, { shape, page, narrow: true });
      assert.equal(rows.length, 6);
      for (const [i, row] of rows.entries()) assert.equal(width(row), SK.MAC_NARROW_UNITS, `${name} ${page} row ${i}`);
      assert.equal(new Set(rows.flat().map((k) => k.id)).size, rows.flat().length, name);
      if (page !== 'abc') continue;
      const letters = rows.flat().filter((k) => /^Key[A-Z]$/.test(k.code || ''));
      assert.equal(letters.length, 26);
      assert.ok(letters.every((k) => k.w === 1));
    }
  });
});

test('the special keys are where a Mac has them', () => {
  each((p, l, shape, name) => {
    for (const narrow of [false, true]) {
      const rows = keys(p, l, { shape, page: 'abc', narrow });
      const before = (code) => { const row = rows.find((r) => r.some((k) => k.code === code)); return row[row.findIndex((k) => k.code === code) - 1].code; };
      assert.equal(before('KeyQ'), 'Tab', name);
      assert.equal(before('KeyA'), shape === 'jp' ? 'ControlLeft' : 'CapsLock', name);
      assert.equal(before('KeyZ'), 'ShiftLeft', name);
      assert.deepEqual(rows[5].slice(0, 4).map((k) => k.code || k.page), ['fn', shape === 'jp' ? 'CapsLock' : 'ControlLeft', 'AltLeft', 'MetaLeft'], name);
    }
  });
});

test('every printable ASCII character is there, as its key on the host layout, whatever shape is drawn', () => {
  each((p, l, shape, name) => {
    for (const narrow of [false, true]) {
      const all = (narrow ? ['abc', 'sym'] : ['abc']).flatMap((page) => keys(p, l, { shape, page, narrow }).flat());
      for (const [ch, [code, shift]] of Object.entries(KC.SYMBOLS[l])) {
        if (ch === ' ') continue;
        if (p === 'macos' && l === 'jp') {
          if (ch === '\\' && !narrow) continue; // Option and the Yen key, as on the Mac itself
          if (ch === '\\') { assert.ok(all.some((k) => k.combo && k.label === ch), name); continue; }
        }
        const k = all.find((x) => x.code === code && (narrow ? x.label === ch && !!x.shift === shift : (shift ? x.shiftLabel : x.label) === ch));
        assert.ok(k, `${name}, narrow ${narrow}: ${ch}`);
      }
      for (const d of '0123456789') assert.ok(all.some((k) => k.code === 'Digit' + d && k.label === d));
    }
  });
});

test('Fn: the arrows are Home, End, PgUp and PgDn; Delete, Insert, F1 to F12 and the input source keys are there; the modifiers stay', () => {
  each((p, l, shape, name) => {
    for (const narrow of [false, true]) {
      const abc = keys(p, l, { shape, page: 'abc', narrow }), fn = keys(p, l, { shape, page: 'fn', narrow });
      const codes = fn.flat().map((k) => k.code || (k.combo || []).join('+'));
      for (const c of ['Home', 'End', 'PageUp', 'PageDown', 'Delete', 'Insert', 'F1', 'F12', 'Escape', 'Tab', 'Enter', 'Space',
        ...(p === 'macos' ? ['Lang1', 'Lang2'] : l === 'jp' ? ['Backquote', 'NonConvert', 'Convert', 'KanaMode'] : [p === 'windows' ? 'AltLeft+Backquote' : 'MetaLeft+Space'])]) {
        if (c === 'Delete' && narrow) { assert.ok(abc.flat().some((k) => k.code === c)); continue; }
        assert.ok(codes.includes(c), `${name}, narrow ${narrow}: ${c}`);
      }
      const a = places(abc), b = places(fn);
      for (const k of abc.flat()) if (k.kind === 'mod' || k.code === 'CapsLock' || /^Key[ASDFGHJKLZXCVBNM]$/.test(k.code || '')) assert.deepEqual(b[k.id], a[k.id], `${name}: ${k.id}`);
      assert.ok(fn.flat().some((k) => k.page === 'abc'), 'the way back');
    }
  });
});

test('every key of the full keyboard is on some page of the Mac one', () => {
  each((p, l, shape, name) => {
    const full = SK.padKeys(p, l, KC.SYMBOLS).flat().map((k) => k.code).filter(Boolean);
    for (const narrow of [false, true]) {
      const all = new Set((narrow ? ['abc', 'sym', 'fn'] : ['abc', 'fn']).flatMap((page) => keys(p, l, { shape, page, narrow }).flat().map((k) => k.code)));
      // (the JIS keyboard of a real Mac has no key left of 1; drawn without one, there is no place for it)
      assert.deepEqual(full.filter((c) => !all.has(c) && !(p === 'macos' && l === 'jp' && c === 'Backquote')), [], `${name}, narrow ${narrow}`);
    }
  });
});

test('what the keys send is taken by the KEY message', () => {
  each((p, l, shape, name) => {
    for (const narrow of [false, true]) for (const page of ['abc', 'sym', 'fn']) {
      for (const k of keys(p, l, { shape, page, narrow }).flat()) {
        if (['ja', 'page', 'gap'].includes(k.kind)) continue;
        for (const c of k.combo || [k.code]) assert.match(c, /^[A-Z][A-Za-z0-9]{0,31}$/, `${name} ${k.id}`);
      }
    }
  });
});

test('up and down share one place, or are beside each other when the rows are low', () => {
  const half = keys('linux-wayland', 'jp', { page: 'abc' })[5], flat = keys('linux-wayland', 'jp', { page: 'abc', flat: true })[5];
  assert.deepEqual(half.slice(-4).map((k) => [k.code, k.part]), [['ArrowLeft', undefined], ['ArrowUp', 'top'], ['ArrowDown', 'bottom'], ['ArrowRight', undefined]]);
  assert.deepEqual(flat.slice(-4).map((k) => [k.code, k.part]), [['ArrowLeft', undefined], ['ArrowDown', undefined], ['ArrowUp', undefined], ['ArrowRight', undefined]]);
});

// ---- the key map ----

const does = (rows) => rows.flat().map((k) => (k.kind === 'mod' ? k.mod : { CapsLock: 'caps', Escape: 'esc', Tab: 'tab' }[k.code])).filter(Boolean);

test('a broken, unknown or incomplete key map is the plain one', () => {
  const plain = SK.plainKeyMap();
  for (const v of [null, 1, 'x', [], {}, { ...plain, ctrl: 'KeyA' }, { ...plain, tab: undefined }, { caps: 'ctrl' },
    { ...plain, ctrl: 'none' }, { ...plain, esc: 'caps' }, JSON.parse('{"__proto__": {"caps": "ctrl"}}')]) {
    assert.deepEqual(SK.cleanKeyMap(v), plain, JSON.stringify(v));
  }
  const swapped = { ...plain, caps: 'ctrl', ctrl: 'caps' };
  assert.deepEqual(SK.cleanKeyMap({ ...swapped, more: 'x' }), swapped);
});

test('no choice loses a key that is needed', () => {
  const needed = ['ctrl', 'alt', 'meta', 'esc', 'tab'];
  // every map that choices can lead to, and every choice from there
  const seen = new Map([[JSON.stringify(SK.plainKeyMap()), SK.plainKeyMap()]]);
  for (const map of seen.values()) for (const p of SK.KEY_PLACES) for (const a of SK.KEY_ACTS) {
    const next = SK.setKeyPlace(map, p, a);
    assert.equal(next[p], a, JSON.stringify([map, p, a]));
    assert.ok(needed.every((n) => Object.values(next).includes(n)), JSON.stringify([map, p, a, next]));
    assert.deepEqual(SK.cleanKeyMap(next), next);
    seen.set(JSON.stringify(next), next);
  }
  assert.ok(seen.size > 1000);
  assert.deepEqual(SK.setKeyPlace(null, 'alt', 'meta'), { ...SK.plainKeyMap(), alt: 'meta', meta: 'alt' }); // swapped
  assert.equal(SK.setKeyPlace(null, 'ctrl', 'none').caps, 'ctrl');
  assert.equal(SK.setKeyPlace(null, 'KeyA', 'ctrl'), null);
});

test('mapped keys say what they send, at the same places', () => {
  each((p, l, shape, name) => {
    for (const narrow of [false, true]) for (const page of ['abc', 'fn']) {
      const rows = keys(p, l, { shape, page, narrow });
      const map = { ...SK.plainKeyMap(), caps: 'ctrl', ctrl: 'caps', alt: 'meta', meta: 'alt' };
      const out = SK.mapKeys(rows, map, p);
      assert.deepEqual(out.map((r) => r.map((k) => k.w)), rows.map((r) => r.map((k) => k.w)));
      assert.equal(new Set(out.flat().map((k) => k.id)).size, out.flat().length, name);
      const plain = {};
      for (const k of rows.flat()) if (k.kind === 'mod' || k.code === 'CapsLock') plain[k.code] = k.label;
      for (const k of out.flat()) if (plain[k.code]) assert.equal(k.label, plain[k.code], `${name}: ${k.id}`);
      const i = rows.flat().findIndex((k) => k.code === 'CapsLock');
      assert.equal(out.flat()[i].code, 'ControlLeft');
      assert.equal(out.flat()[i].kind, 'mod');
    }
  });
});

test('Caps Lock as Esc, or as nothing', () => {
  const rows = keys('macos', 'us', { page: 'abc' });
  const caps = (act) => SK.mapKeys(rows, SK.setKeyPlace(null, 'caps', act), 'macos')[3][0];
  assert.deepEqual([caps('esc').code, caps('esc').label, caps('esc').repeat], ['Escape', 'Esc', false]);
  assert.deepEqual([caps('none').kind, caps('none').code, caps('none').label], ['none', undefined, '']);
});

test('a keyboard without a Caps Lock key has all of the map that it can have', () => {
  const needed = ['ctrl', 'alt', 'meta', 'esc', 'tab'];
  const plain = SK.plainKeyMap();
  const seen = new Map([[JSON.stringify(plain), plain]]);
  for (const map of seen.values()) for (const p of SK.KEY_PLACES) for (const a of SK.KEY_ACTS) {
    const next = SK.setKeyPlace(map, p, a);
    seen.set(JSON.stringify(next), next);
  }
  for (const os of OSES) for (const rows of [SK.padKeys(os, 'us', KC.SYMBOLS), SK.bigKeys(os, 'jp', KC.SYMBOLS, 'abc')]) {
    for (const map of seen.values()) {
      const real = SK.keyMapFor(rows, map);
      const out = does(SK.mapKeys(rows, map, os));
      assert.ok(needed.every((n) => out.includes(n)), JSON.stringify([os, map, out]));
      // a place differs from the map only to get its own key back, and only if the map has that key at Caps Lock's place,
      // or at a place that got its own back
      for (const p of needed) if (real[p] !== map[p]) assert.equal(real[p], p);
      if (needed.every((n) => needed.some((p) => map[p] === n))) assert.deepEqual(real, map);
    }
    const both = { ...plain, caps: 'ctrl', ctrl: 'caps', alt: 'meta', meta: 'alt', esc: 'tab', tab: 'esc' };
    assert.deepEqual(SK.keyMapFor(rows, both), { ...both, ctrl: 'ctrl' }); // the others stay swapped
    assert.deepEqual(SK.keyMapFor(rows, { ...plain, caps: 'ctrl', ctrl: 'alt', alt: 'none' }), { ...plain, caps: 'ctrl' });
  }
  for (const narrow of [false, true]) { // with the key, all of it
    const both = { ...plain, caps: 'ctrl', ctrl: 'caps', alt: 'meta', meta: 'alt' };
    assert.deepEqual(SK.keyMapFor(keys('windows', 'us', { page: 'fn', narrow }), both), both);
  }
});

test('a keyboard without a Caps Lock key keeps a needed key that the map would take from it', () => {
  const swapped = { ...SK.plainKeyMap(), caps: 'ctrl', ctrl: 'caps' };
  const alts = { ...SK.plainKeyMap(), alt: 'meta', meta: 'alt' };
  for (const rows of [SK.padKeys('windows', 'us', KC.SYMBOLS), SK.bigKeys('windows', 'us', KC.SYMBOLS, 'abc')]) {
    assert.ok(does(SK.mapKeys(rows, swapped, 'windows')).includes('ctrl'));
    const at = rows.flat().findIndex((k) => k.mod === 'alt');
    assert.equal(SK.mapKeys(rows, alts, 'windows').flat()[at].mod, 'meta');
  }
});
