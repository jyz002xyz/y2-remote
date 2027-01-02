// Unit tests for the notebook layout (Duo stage 2, 2026-12-22): the split and the placement (web/layout.js), the own
// keyboard (web/softkeys.js: padKeys, createKeyPad, swipeKeys) and the trackpad (web/touch.js: createTrackpad).
// Run: node --test web/test/notebook.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const L = require('../layout.js');
const SK = require('../softkeys.js');
const T = require('../touch.js');
const KC = require('../keychars.js');

// ---- split and placement ----

// The manual split's top part shrinks to the video's height and gives the rest to the keyboard and the trackpad
// (1935: black bands above and below the video); a split at the fold is kept as it is
test('fitStage gives the height the video does not use to the bottom part', () => {
  const s = L.splitOf(null, true, 0.6, 390, 760); // top 456, bottom 304
  const f = L.fitStage(s, 390, 16 / 10); // the video is 244 high
  assert.deepEqual(f.top, { top: 0, height: 244 });
  assert.deepEqual(f.bottom, { top: 244, height: 516 });
  const p = L.notebookLayout(f, 390, 40, L.STRIP_H);
  const q = L.notebookLayout(s, 390, 40, L.STRIP_H);
  // both grow: the rows from 26 to 44 px, the trackpad from 78 to 182 px
  assert.equal(q.keyboard.rowH, L.KEY_ROW_MIN);
  assert.equal(p.keyboard.rowH, L.KEY_ROW_MAX);
  assert.ok(p.pad.height > q.pad.height + 100, `pad ${p.pad.height} vs ${q.pad.height}`);
  assert.equal(p.pad.top + p.pad.height, 760);
  // a video higher than the top part, the fold, no video size: unchanged
  assert.equal(L.fitStage(s, 390, 0.5), s);
  const seg = L.splitOf([{ left: 0, top: 0, width: 390, height: 400 }, { left: 0, top: 420, width: 390, height: 400 }], false, 0, 390, 820);
  assert.equal(L.fitStage(seg, 390, 16 / 10), seg);
  assert.equal(L.fitStage(s, 390, 0), s);
  // never lower than STAGE_MIN (a very wide video)
  assert.equal(L.fitStage(s, 390, 10).top.height, L.STAGE_MIN);
});

const seg = (top, height, width) => ({ left: 0, top, width: width || 816, height });

test('two segments one above the other split the screen at the fold', () => {
  const s = L.splitOf([seg(0, 451), seg(451, 451)], false, 0.55, 816, 902);
  assert.deepEqual(s, { top: { top: 0, height: 451 }, bottom: { top: 451, height: 451 }, source: 'segments' });
  // a gap (the hinge) between them is left empty
  const g = L.splitOf([seg(460, 440), seg(0, 440)], false, 0.55, 816, 900);
  assert.deepEqual(g.top, { top: 0, height: 440 });
  assert.deepEqual(g.bottom, { top: 460, height: 440 });
});

test('one segment, side-by-side segments or a bottom too low: not split by the segments', () => {
  assert.equal(L.splitOf([seg(0, 902)], false, 0.55, 816, 902), null);
  const book = [{ left: 0, top: 0, width: 408, height: 902 }, { left: 408, top: 0, width: 408, height: 902 }];
  assert.equal(L.splitOf(book, false, 0.55, 816, 902), null);
  assert.equal(L.splitOf([seg(0, 200), seg(200, L.NOTEBOOK_MIN_BOTTOM - 1)], false, 0.55, 816, 419), null);
});

test('the manual switch splits at the ratio (kept between 0.5 and 0.7)', () => {
  assert.deepEqual(L.splitOf(null, true, 0.55, 390, 844), { top: { top: 0, height: 464 }, bottom: { top: 464, height: 380 }, source: 'manual' });
  assert.equal(L.splitOf(null, true, 0.9, 390, 1000).top.height, 700);
  assert.equal(L.splitOf(null, true, 0.1, 390, 1000).top.height, 500);
  assert.equal(L.splitOf(null, true, 0.55, 844, 390), null); // too low for the keyboard and the trackpad
  assert.equal(L.splitOf(null, false, 0.55, 390, 844), null);
});

test('the bottom part holds the bar, six key rows and the trackpad', () => {
  const s = L.splitOf([seg(0, 451), seg(451, 451)], false, 0.55, 816, 902);
  const p = L.notebookLayout(s, 816, 40);
  assert.deepEqual(p.stage, { left: 0, top: 0, width: 816, height: 451 });
  assert.deepEqual(p.bar, { left: 0, top: 451, width: 816, height: 40 });
  assert.equal(p.keyboard.top, 491);
  assert.equal(p.keyboard.height, p.keyboard.rowH * 6);
  assert.ok(p.keyboard.rowH >= L.KEY_ROW_MIN && p.keyboard.rowH <= L.KEY_ROW_MAX);
  assert.equal(p.pad.top, p.keyboard.top + p.keyboard.height);
  assert.equal(p.pad.top + p.pad.height, 902);
  assert.ok(p.pad.height >= L.PAD_MIN);
});

test('the suggestion strip goes between the bar and the keyboard; the rest stays in the bottom part', () => {
  const s = L.splitOf(null, true, 0.55, 390, 844);
  const p = L.notebookLayout(s, 390, 40, L.STRIP_H);
  assert.deepEqual(p.strip, { left: 0, top: s.bottom.top + 40, width: 390, height: L.STRIP_H });
  assert.equal(p.keyboard.top, p.strip.top + p.strip.height);
  assert.equal(p.pad.top, p.keyboard.top + p.keyboard.height);
  assert.equal(p.pad.top + p.pad.height, 844);
  // without the strip, nothing changes from before
  const q = L.notebookLayout(s, 390, 40);
  assert.equal(q.strip.height, 0);
  assert.equal(q.keyboard.top, s.bottom.top + 40);
  // a very low bottom part: the strip never pushes anything out
  const r = L.notebookLayout({ top: { top: 0, height: 300 }, bottom: { top: 300, height: 60 } }, 382, 40, L.STRIP_H);
  assert.equal(r.strip.height, 20);
  assert.equal(r.keyboard.height, 0);
});

test('a low bottom part makes the key rows shorter (not below the minimum)', () => {
  const p = L.notebookLayout({ top: { top: 0, height: 300 }, bottom: { top: 300, height: 260 } }, 382, 40);
  assert.equal(p.keyboard.rowH, L.KEY_ROW_MIN);
  assert.equal(p.pad.top + p.pad.height, 560);
  assert.ok(p.pad.height >= 0);
});

// ---- the own keyboard ----

const flat = (rows) => rows.flat();
const byCode = (rows, code) => flat(rows).find((k) => k.code === code);

test('us keyboard: labels from the layout, Shift labels, the OS modifiers', () => {
  const rows = SK.padKeys('windows', 'us', KC.SYMBOLS);
  assert.equal(rows.length, 6);
  assert.equal(byCode(rows, 'KeyA').label, 'a');
  assert.equal(byCode(rows, 'KeyA').shiftLabel, 'A');
  assert.equal(byCode(rows, 'Digit2').shiftLabel, '@');
  assert.equal(byCode(rows, 'Quote').label, "'");
  assert.equal(byCode(rows, 'Quote').shiftLabel, '"');
  assert.equal(byCode(rows, 'IntlYen'), undefined);
  const mods = flat(rows).filter((k) => k.kind === 'mod').map((k) => k.label);
  assert.deepEqual(mods, ['Ctrl', 'Shift', 'Shift', 'Ctrl', 'Win', 'Alt']);
  assert.deepEqual(flat(rows).find((k) => k.id === 'k-ime').combo, ['AltLeft', 'Backquote']);
  assert.ok(flat(rows).some((k) => k.kind === 'ios'));
  assert.equal(byCode(rows, 'Backspace').repeat, true);
  assert.equal(byCode(rows, 'KeyA').repeat, false);
  assert.equal(byCode(rows, 'F12').label, 'F12');
});

test('jp keyboard: the JIS keys and their labels', () => {
  const rows = SK.padKeys('windows', 'jp', KC.SYMBOLS);
  assert.equal(byCode(rows, 'Digit2').shiftLabel, '"');
  assert.equal(byCode(rows, 'BracketLeft').label, '@');
  assert.equal(byCode(rows, 'IntlYen').shiftLabel, '|');
  assert.equal(byCode(rows, 'IntlRo').shiftLabel, '_');
  assert.equal(byCode(rows, 'Equal').label, '^');
  for (const c of ['NonConvert', 'Convert', 'KanaMode', 'Backquote']) assert.ok(byCode(rows, c), c);
});

test('macOS keyboard: the Mac modifier marks, Eisu and Kana', () => {
  const rows = SK.padKeys('macos', 'us', KC.SYMBOLS);
  const mods = flat(rows).filter((k) => k.kind === 'mod').map((k) => k.mod);
  assert.deepEqual(mods, ['ctrl', 'shift', 'shift', 'ctrl', 'alt', 'meta']);
  assert.ok(byCode(rows, 'Lang1') && byCode(rows, 'Lang2'));
});

test('home position: the rows from the digits to Z stand against each other as on a real keyboard', () => {
  for (const p of ['windows', 'linux-wayland', 'macos']) {
    for (const l of ['us', 'jp']) {
      const rows = SK.padKeys(p, l, KC.SYMBOLS);
      const at = {}; // id -> its middle, in units
      for (const row of rows.slice(1, 5)) {
        let x = 0;
        for (const k of row) { at[k.id] = x + k.w / 2; x += k.w; }
        // the A row on jp ends with the lower part of Enter, a key of the Q row
        if (l === 'jp' && row === rows[3]) x += rows[2][rows[2].length - 1].tall;
        assert.equal(x, SK.PAD_UNITS, `${p} ${l}`);
      }
      assert.equal(at['k-KeyQ'] - at['k-Digit1'], 0.5);
      assert.equal(at['k-KeyA'] - at['k-KeyQ'], 0.25);
      assert.equal(at['k-KeyZ'] - at['k-KeyA'], 0.5);
      // the Ctrl left of A is another key of the same modifier as the one at the bottom left
      const ctrl = flat(rows).filter((k) => k.mod === 'ctrl');
      assert.deepEqual(ctrl.map((k) => k.id), ['m-ctrl-a', 'm-ctrl']);
      assert.equal(ctrl[0].code, ctrl[1].code);
      assert.equal(new Set(flat(rows).map((k) => k.id)).size, flat(rows).length); // no id twice
      const enter = flat(rows).filter((k) => k.code === 'Enter');
      assert.deepEqual(enter.map((k) => [k.id, k.w, k.tall]), [l === 'jp' ? ['k-Enter', 1.5, 1.25] : ['k-Enter', 2.25, undefined]]);
    }
  }
});

// ---- the big keys ----

const PAGES = ['abc', 'num', 'sym', 'fn'];
function eachBig(f) {
  for (const p of ['windows', 'linux-wayland', 'macos']) for (const l of ['us', 'jp']) {
    f(p, l, PAGES.map((page) => SK.bigKeys(p, l, KC.SYMBOLS, page)));
  }
}

test('big keys: every page has five rows of ten keys (Enter fills the end of the last), no id twice, and the letters are one key wide', () => {
  eachBig((p, l, pages) => {
    for (const rows of pages) {
      assert.equal(rows.length, 5);
      rows.forEach((r, i) => assert.equal(r.reduce((a, k) => a + k.w, 0), SK.BIG_UNITS - (i === 4 ? 1.5 : 0), `${p} ${l}`));
      assert.equal(new Set(flat(rows).map((k) => k.id)).size, flat(rows).length);
    }
    for (const k of flat(pages[0])) if (/^Key/.test(k.code || '')) assert.equal(k.w, 1);
    assert.equal(flat(pages[0]).filter((k) => /^Key[A-Z]$/.test(k.code || '')).length, 26);
  });
});

test('big keys: every printable ASCII character is there and is sent as its key on the host layout', () => {
  eachBig((p, l, pages) => {
    const all = flat(pages.map(flat));
    for (const [ch, [code, shift]] of Object.entries(KC.SYMBOLS[l])) {
      if (ch === ' ') continue;
      const k = all.find((x) => x.label === ch && x.kind === 'key');
      assert.ok(k, `${p} ${l}: ${ch}`);
      if (ch === '\\' && p === 'macos' && l === 'jp') { // its key there types "_"
        assert.deepEqual(k.combo, ['AltLeft', 'IntlYen']);
        continue;
      }
      assert.equal(k.code, code);
      assert.equal(!!k.shift, shift);
      if (shift) assert.equal(k.shiftLabel, ch); // Shift on as well: the same character
    }
    for (const d of '0123456789') assert.ok(byCode(pages[1], 'Digit' + d));
  });
});

test('big keys: every key of the full keyboard is on some page; the modifiers, Esc, Tab, the arrows, Backspace, Space and Enter on all', () => {
  eachBig((p, l, pages) => {
    // (a key of the full keyboard with symbols only is there as its characters: above)
    const have = new Set(flat(pages.map(flat)).map((k) => k.code || (k.combo || []).join('+')));
    for (const k of flat(SK.padKeys(p, l, KC.SYMBOLS))) {
      if (p === 'macos' && l === 'jp' && k.code === 'Backquote') continue; // no such key on a Mac's JIS keyboard (Eisu and Kana)
      if (k.kind === 'key') assert.ok(have.has(k.code || k.combo.join('+')), `${p} ${l}: ${k.id}`);
    }
    for (const rows of pages) {
      const codes = flat(rows).map((k) => k.code);
      for (const c of ['Escape', 'Tab', 'ControlLeft', 'AltLeft', 'MetaLeft', 'ShiftLeft', 'ArrowLeft', 'ArrowDown', 'ArrowUp', 'ArrowRight', 'Backspace', 'Space', 'Enter', 'Comma', 'Period']) {
        assert.equal(codes.filter((x) => x === c).length >= 1, true, `${p} ${l}: ${c}`);
      }
      for (const kind of ['ja', 'page']) assert.ok(flat(rows).some((k) => k.kind === kind));
      // the switches to the device's keyboard and to the 12 keys are in the strip
      assert.ok(!flat(rows).some((k) => k.kind === 'ios' || k.kind === 'layout'));
      // the letters are one touch away
      if (rows !== pages[0]) assert.ok(flat(rows).some((k) => k.page === 'abc'));
    }
  });
});

test('big keys: the A row is half a key in; the keys around the letters are at the same places on every page', () => {
  const en = SK.bigKeys('windows', 'jp', KC.SYMBOLS, 'abc')[2];
  assert.deepEqual([en[0], en[10]].map((k) => [k.kind, k.near, k.w]), [['gap', 'k-KeyA', 0.5], ['gap', 'k-KeyL', 0.5]]);
  const place = (rows, id) => {
    for (const [i, r] of rows.entries()) {
      let x = 0;
      for (const k of r) {
        if (k.id === id) return [i, x, k.w, k.tall];
        x += k.w;
      }
    }
    return null;
  };
  eachBig((p, l, pages) => {
    pages.forEach((rows, n) => {
      const same = (a) => JSON.stringify(a) === JSON.stringify(pages[0][0]);
      assert.ok(same(rows[0]), `${p} ${l} ${PAGES[n]}: the top row`);
      assert.equal(rows[0][9].code, 'Backspace');
      for (const id of ['m-shift', 'ja', 'k-Comma', 'k-Space', 'k-Period', 'long', 'k-Enter']) {
        assert.deepEqual(place(rows, id), place(pages[0], id), `${p} ${l} ${PAGES[n]}: ${id}`);
      }
      // Enter: from the third row of letters to the end of the bottom row, one key
      assert.deepEqual(place(rows, 'k-Enter'), [3, 8.5, 1.5, 1.5]);
      assert.equal(flat(rows).filter((k) => k.code === 'Enter').length, 1);
      assert.deepEqual(rows[4].slice(0, 2).map((k) => k.page), [['num', 'fn'], ['abc', 'fn'], ['abc', 'fn'], ['num', 'abc']][n]);
      assert.equal(rows[4][4].w, 2.5);
      assert.deepEqual([rows[4][6].code, rows[4][6].shift], KC.SYMBOLS[l]['-']);
    });
    // between the digits and the symbols: the same place on both
    assert.deepEqual(place(pages[1], 'p-sym'), place(pages[2], 'p-num'));
  });
});

test('big keys: five rows, higher than the six of the full keyboard; the choice is kept for narrow and wide windows', () => {
  const s = L.splitOf(null, true, 0.55, 390, 844);
  const full = L.notebookLayout(s, 390, 40, L.STRIP_H), big = L.notebookLayout(s, 390, 40, L.STRIP_H, true);
  assert.ok(big.keyboard.rowH > full.keyboard.rowH);
  assert.equal(big.keyboard.height, big.keyboard.rowH * 5);
  assert.equal(big.pad.top + big.pad.height, 844);
  assert.ok(big.pad.height >= L.PAD_MIN);
  assert.deepEqual([382, 470, 599, 600, 669, 816, 951].map(L.widthClass), ['narrow', 'narrow', 'narrow', 'wide', 'wide', 'wide', 'wide']);
});

test('a page key tells where it was touched and lifted; its finger taken away is told too', () => {
  const got = [];
  const pad = SK.createKeyPad({ emit: (a) => got.push(a), now: () => 0, setTimer: () => 1, clearTimer: () => {} });
  const key = { id: 'p-num', kind: 'page', page: 'num' };
  pad.down(1, key, 10, 20);
  pad.move(1, 50, 5);
  pad.up(1, 60, 7);
  assert.deepEqual(got, [{ t: 'press', key, on: true, x: 10, y: 20 }, { t: 'press', key, on: false }, { t: 'key', key, x: 60, y: 7 }]);
  got.length = 0;
  pad.down(1, key, 10, 20);
  pad.cancel(1);
  assert.deepEqual(got.map((a) => a.t), ['press', 'press', 'cancel']);
});

test('the outline of a key over two rows: one closed line, all its corners round, also when the notch is narrow', () => {
  assert.equal(SK.tallKeyPath(80, 85, 41, 14, 5, 0),
    'M5 0H75A5 5 0 0 1 80 5V80A5 5 0 0 1 75 85H19A5 5 0 0 1 14 80V46A5 5 0 0 0 9 41H5A5 5 0 0 1 0 36V5A5 5 0 0 1 5 0Z');
  // the inner edge of a border of 1 px: every line 1 px inside
  assert.equal(SK.tallKeyPath(80, 85, 41, 14, 5, 1),
    'M5 1H75A4 4 0 0 1 79 5V80A4 4 0 0 1 75 84H19A4 4 0 0 1 15 80V46A6 6 0 0 0 9 40H5A4 4 0 0 1 1 36V5A4 4 0 0 1 5 1Z');
  // no notch (Enter of the big keys): a plain box with four round corners
  assert.equal(SK.tallKeyPath(60, 85, 41, 0, 5, 0), 'M5 0H55A5 5 0 0 1 60 5V80A5 5 0 0 1 55 85H5A5 5 0 0 1 0 80V5A5 5 0 0 1 5 0Z');
  assert.equal(SK.tallKeyPath(60, 85, 41, 0, 5, 1), 'M5 1H55A4 4 0 0 1 59 5V80A4 4 0 0 1 55 84H5A4 4 0 0 1 1 80V5A4 4 0 0 1 5 1Z');
  // a notch of 6 px: its two corners are 3 px and meet
  assert.match(SK.tallKeyPath(36, 49, 23, 6, 5, 0), /V26A3 3 0 0 0 3 23H3A3 3 0 0 1 0 20V5/);
});

test('every key has a code or a combination that the KEY message takes', () => {
  for (const p of ['windows', 'linux-wayland', 'macos']) {
    for (const l of ['us', 'jp']) {
      for (const k of flat(SK.padKeys(p, l, KC.SYMBOLS))) {
        if (k.kind === 'ios' || k.kind === 'ja' || k.kind === 'layout') continue;
        const codes = k.combo || [k.code];
        for (const c of codes) assert.match(c, /^[A-Z][A-Za-z0-9]{0,31}$/, `${p} ${l} ${k.id}`);
      }
    }
  }
});

test('four-finger swipes: the public shortcuts of each OS', () => {
  assert.deepEqual(SK.swipeKeys('windows', 'left'), ['MetaLeft', 'ControlLeft', 'ArrowLeft']);
  assert.deepEqual(SK.swipeKeys('linux-wayland', 'up'), ['MetaLeft']);
  assert.deepEqual(SK.swipeKeys('macos', 'right'), ['ControlLeft', 'ArrowRight']);
  assert.equal(SK.swipeKeys('windows', 'down'), null);
});

// A fake clock and timers
function clock() {
  let t = 0;
  const timers = new Map();
  let n = 0;
  return {
    now: () => t,
    setTimer: (fn, ms) => { const id = ++n; timers.set(id, { fn, at: t + ms }); return id; },
    clearTimer: (id) => timers.delete(id),
    advance(ms) {
      const end = t + ms;
      for (;;) {
        const due = [...timers.entries()].filter(([, v]) => v.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
        if (!due) break;
        t = due[1].at;
        timers.delete(due[0]);
        due[1].fn();
      }
      t = end;
    },
  };
}

function pad() {
  const c = clock();
  const out = [];
  const p = SK.createKeyPad({ emit: (a) => { if (a.t !== 'press') out.push(a.t === 'gesture' ? `gesture ${a.ids.join(',')}` : `${a.t} ${a.key.id}`); }, ...c });
  return { p, c, out };
}
const keyA = { id: 'k-KeyA', code: 'KeyA', kind: 'key', repeat: false };
const keyB = { id: 'k-KeyB', code: 'KeyB', kind: 'key', repeat: false };
const keyC = { id: 'k-KeyC', code: 'KeyC', kind: 'key', repeat: false };
const bs = { id: 'k-Backspace', code: 'Backspace', kind: 'key', repeat: true };
const ctrl = { id: 'm-ctrl', mod: 'ctrl', kind: 'mod' };

test('a modifier that was held long enough is pressed alone, also when the page hears of the lift first', () => {
  for (const [held, want] of [[SK.LONG_MS - 1, 'key'], [SK.LONG_MS, 'alone']]) {
    let t = 0;
    const out = [];
    const p = SK.createKeyPad({ emit: (a) => { if (a.t !== 'press') out.push(a.t); }, now: () => t, setTimer: () => 1, clearTimer: () => {} });
    p.down(1, ctrl, 0, 0);
    t = held;
    p.up(1, 0, 0);
    assert.deepEqual(out, [want]);
  }
});

test('a slide that began early is no drag, also when the page hears of it after the timer of the long press', () => {
  for (const [moved, drag] of [[120, undefined], [SK.LONG_MS, true]]) {
    let t = 0, due = null;
    const out = [];
    const p = SK.createKeyPad({ emit: (a) => { if (a.t === 'gesture') out.push(a.drag); }, now: () => t, face: () => 'slide',
      setTimer: (fn) => { due = fn; return 1; }, clearTimer: () => { due = null; } });
    p.down(1, keyA, 0, 0);
    t = SK.LONG_MS;
    due();
    t = moved;
    p.move(1, 40, 0);
    assert.deepEqual(out, [drag]);
  }
});

test('a busy page does not make a long press of a short one', () => {
  // busy: the timers of that time run late, before the page is told that the finger lifted
  for (const key of [ctrl, bs, { ...bs, id: 'k-Space', code: 'Space' }]) {
    for (const [busy, lifts, want] of [[0, false, true], [20, true, false], [900, true, false], [900, false, true]]) {
      let t = 0, due = null;
      const out = [];
      const p = SK.createKeyPad({ emit: (a) => { if (a.t !== 'press') out.push(a.t); }, now: () => t, face: () => 'space',
        setTimer: (fn, ms) => { due = { fn, ms }; return 1; }, clearTimer: () => { due = null; } });
      p.down(1, key, 0, 0);
      const first = due;
      t = first.ms + busy;
      due = null;
      first.fn();
      if (lifts) { t = 100; p.up(1, 0, 0); } // (for a touch the clock says when it was made: web/app.js, timed)
      else if (due && busy) { const next = due; t += next.ms; next.fn(); }
      assert.equal(out.some((a) => ['alone', 'repeat', 'pad'].includes(a)), want, `${key.id} busy=${busy} lifts=${lifts}: ${out}`);
      assert.equal(out.includes('key'), !want, `${key.id} busy=${busy} lifts=${lifts}: ${out}`);
    }
  }
});

test('a page that is always late gets the long press all the same, after a few waits', () => {
  for (const [late, timers] of [[19, 1], [20, 2], [99, 2], [300, 6]]) {
    let t = 0, due = null, n = 0;
    const out = [];
    const p = SK.createKeyPad({ emit: (a) => { if (a.t !== 'press') out.push(a.t); }, now: () => t,
      setTimer: (fn, ms) => { due = { fn, ms }; return 1; }, clearTimer: () => { due = null; } });
    p.down(1, ctrl, 0, 0);
    while (!out.length && n < 20) { const d = due; t += d.ms + late; n++; d.fn(); }
    assert.deepEqual([late, out, n], [late, ['alone'], timers]);
  }
});

test('Space is a space when a password field comes before it has rested', () => {
  let t = 0, due = null, face = 'space';
  const out = [];
  const p = SK.createKeyPad({ emit: (a) => { if (a.t !== 'press') out.push(a.t); }, now: () => t, face: () => face,
    setTimer: (fn, ms) => { due = { fn, ms }; return 1; }, clearTimer: () => { due = null; } });
  p.down(1, { ...bs, id: 'k-Space', code: 'Space' }, 0, 0);
  face = 'apart';
  t = due.ms;
  due.fn();
  p.up(1, 0, 0);
  assert.deepEqual(out, ['key']);
});

test('a touch the page hears of late does not put off the long press: only a late timer does', () => {
  let touch = 0, due = null;
  const out = [];
  const p = SK.createKeyPad({ emit: (a) => { if (a.t !== 'press') out.push(a.t); }, now: () => touch ?? 1000, clock: () => page,
    setTimer: (fn, ms) => { due = { fn, ms }; return 1; }, clearTimer: () => { due = null; } });
  let page = 300; // the finger touched at 0
  p.down(1, ctrl, 0, 0);
  touch = null;
  page += due.ms;
  due.fn();
  assert.deepEqual(out, ['alone']);
});

test('a key is sent when its finger lifts; two fingers are two keys', () => {
  const { p, out } = pad();
  p.down(1, keyA);
  assert.deepEqual(out, []);
  p.up(1);
  p.down(2, keyA); p.down(3, keyB); p.up(3); p.up(2);
  assert.deepEqual(out, ['key k-KeyA', 'key k-KeyB', 'key k-KeyA']);
});

test('G2: three fingers at almost the same time drop their keys and become a gesture', () => {
  const { p, c, out } = pad();
  p.down(1, keyA); c.advance(30); p.down(2, keyB); c.advance(30); p.down(3, keyC);
  p.up(1); p.up(2); p.up(3);
  assert.deepEqual(out, ['gesture 1,2,3']);
});

test('G2: a slower third finger is a key (fast typing is not taken for a gesture)', () => {
  const { p, c, out } = pad();
  p.down(1, keyA); c.advance(80); p.down(2, keyB); c.advance(80); p.down(3, keyC);
  p.up(1); p.up(2); p.up(3);
  assert.deepEqual(out, ['key k-KeyA', 'key k-KeyB', 'key k-KeyC']);
});

test('a held Backspace repeats while held and is not sent again on the lift', () => {
  const { p, c, out } = pad();
  p.down(1, bs);
  c.advance(SK.REPEAT_DELAY_MS - 1);
  assert.deepEqual(out, []);
  c.advance(1 + SK.REPEAT_MS * 2);
  p.up(1);
  assert.deepEqual(out, ['repeat k-Backspace', 'repeat k-Backspace', 'repeat k-Backspace']);
  p.down(2, bs); p.up(2);
  assert.equal(out[out.length - 1], 'key k-Backspace');
});

test('a pad that is reset while it sends a repeat does not go on repeating', () => {
  const c = clock();
  let n = 0;
  const p = SK.createKeyPad({ emit: (a) => { if (a.t === 'repeat') { n++; p.reset(); } }, ...c });
  p.down(1, bs);
  c.advance(SK.REPEAT_DELAY_MS + SK.REPEAT_MS * 20);
  assert.equal(n, 1);
});

test('a held key does not go on when another key was drawn in its place; the others do', () => {
  const { p, c, out } = pad();
  p.down(1, bs);
  c.advance(SK.REPEAT_DELAY_MS);
  p.redrawn(() => true); // the same keys again
  c.advance(SK.REPEAT_MS);
  p.redrawn((k) => k.code !== 'Backspace');
  c.advance(SK.REPEAT_MS * 20);
  p.up(1);
  assert.deepEqual(out, ['repeat k-Backspace', 'repeat k-Backspace']);
  // before it repeats: the key that it showed when it was touched, once
  p.down(2, bs);
  p.redrawn(() => false);
  c.advance(SK.REPEAT_DELAY_MS * 2);
  p.up(2);
  assert.deepEqual(out.slice(2), ['key k-Backspace']);
});

test('a modifier: a tap is a tap, a long press is "alone"; a cancelled finger sends nothing', () => {
  const { p, c, out } = pad();
  p.down(1, ctrl); p.up(1);
  p.down(2, ctrl); c.advance(SK.LONG_MS); p.up(2);
  p.down(3, keyA); p.cancel(3);
  assert.deepEqual(out, ['key m-ctrl', 'alone m-ctrl']);
});

// ---- the trackpad ----

function trackpad() {
  const c = clock();
  const out = [];
  const tp = T.createTrackpad({ emit: (a) => out.push(a), now: c.now });
  return { tp, c, out };
}
const kinds = (out) => out.map((a) => a.t === 'button' ? `button ${a.b}` : a.t === 'swipe' ? `swipe ${a.dir}` : a.t);

test('one finger: a slide moves the pointer by the finger movement; a tap is a left click', () => {
  const { tp, c, out } = trackpad();
  tp.down(1, 100, 100); tp.move(1, 104, 100); // within the slop: nothing
  assert.deepEqual(out, []);
  tp.move(1, 130, 110); tp.move(1, 140, 115); tp.up(1);
  assert.deepEqual(kinds(out), ['move', 'move']);
  assert.deepEqual([out[0].dx, out[0].dy, out[1].dx, out[1].dy], [30, 10, 10, 5]);
  out.length = 0;
  c.advance(1000);
  tp.down(2, 50, 50); c.advance(80); tp.up(2);
  assert.deepEqual(kinds(out), ['button 1', 'button 0']);
});

test('one finger: tap, then touch again and slide: the left button held while moving', () => {
  const { tp, c, out } = trackpad();
  tp.down(1, 50, 50); tp.up(1);
  out.length = 0;
  c.advance(150);
  tp.down(2, 52, 50); tp.move(2, 90, 50); tp.move(2, 120, 60); tp.up(2);
  assert.deepEqual(kinds(out), ['button 1', 'move', 'move', 'button 0']);
});

test('two fingers: a tap is a right click, a slide scrolls', () => {
  const { tp, c, out } = trackpad();
  tp.down(1, 50, 50); tp.down(2, 80, 50); c.advance(100); tp.up(1); tp.up(2);
  assert.deepEqual(kinds(out), ['button 2', 'button 0']);
  out.length = 0;
  c.advance(1000);
  tp.down(1, 50, 50); tp.down(2, 80, 50); tp.move(1, 50, 80); tp.move(2, 80, 80); tp.up(1); tp.up(2);
  assert.ok(out.length > 0 && out.every((a) => a.t === 'scroll'));
});

test('three fingers: a slide drags with the left button, a tap is a middle click', () => {
  const { tp, c, out } = trackpad();
  tp.down(1, 50, 50); tp.down(2, 80, 50); tp.down(3, 110, 50);
  for (const [i, x] of [[1, 50], [2, 80], [3, 110]]) tp.move(i, x + 30, 60);
  tp.up(1); tp.up(2); tp.up(3);
  assert.deepEqual(kinds(out).filter((k) => k !== 'move'), ['button 1', 'button 0']);
  assert.ok(kinds(out).includes('move'));
  out.length = 0;
  c.advance(1000);
  tp.down(1, 50, 50); tp.down(2, 80, 50); tp.down(3, 110, 50); c.advance(100); tp.up(1); tp.up(2); tp.up(3);
  assert.deepEqual(kinds(out), ['button 4', 'button 0']);
});

test('four fingers: a swipe left is reported once', () => {
  const { tp, out } = trackpad();
  for (let i = 1; i <= 4; i++) tp.down(i, 100 + i * 30, 100);
  for (let i = 1; i <= 4; i++) tp.move(i, 100 + i * 30 - 60, 100);
  for (let i = 1; i <= 4; i++) tp.move(i, 100 + i * 30 - 90, 100);
  for (let i = 1; i <= 4; i++) tp.up(i);
  assert.deepEqual(kinds(out), ['swipe left']);
});

test('a finger added during a three-finger drag releases the button and ignores the rest', () => {
  const { tp, out } = trackpad();
  tp.down(1, 50, 50); tp.down(2, 80, 50); tp.down(3, 110, 50);
  for (const [i, x] of [[1, 50], [2, 80], [3, 110]]) tp.move(i, x + 30, 60);
  tp.down(4, 200, 60);
  tp.move(1, 150, 90);
  for (let i = 1; i <= 4; i++) tp.up(i);
  const k = kinds(out);
  assert.equal(k.filter((x) => x === 'button 1').length, 1);
  assert.equal(k[k.length - 1], 'button 0');
  assert.equal(tp.held, 0);
});
