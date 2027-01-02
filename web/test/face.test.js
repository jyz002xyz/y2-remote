// Unit tests for the keys that are the trackpad too (2026-12-28): the hold of Space and the slides on the keys
// (web/softkeys.js createKeyPad, face) and the placement (web/layout.js notebookLayout, slim).
// Run: node --test web/test/face.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const L = require('../layout.js');
const SK = require('../softkeys.js');
const F = require('../flick.js');
const T = require('../touch.js');

function pad(face) {
  let t = 0, n = 0;
  const timers = new Map();
  const out = [];
  const o = { face };
  const p = SK.createKeyPad({
    face: () => o.face,
    swipe: (key) => (face === 'swipe' && key.code !== 'Space' ? { w: 30, h: 40 } : null),
    emit: (a) => {
      if (a.t === 'press') return;
      out.push(a.t === 'gesture' ? `gesture ${a.ids.join(',')}${a.slid ? ' slid' : ''}${a.drag ? ' drag' : ''}` : a.t === 'pad' ? `pad ${a.on}`
        : a.t === 'slide' ? `slide ${a.dx},${a.dy}` : a.t === 'swipe' ? `swipe ${a.phase}` : `${a.t} ${a.key.id}`);
    },
    now: () => t,
    setTimer: (fn, ms) => { timers.set(++n, { fn, at: t + ms }); return n; },
    clearTimer: (id) => timers.delete(id),
  });
  const advance = (ms) => {
    const end = t + ms;
    for (;;) {
      const due = [...timers.entries()].filter(([, v]) => v.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
      if (!due) break;
      t = due[1].at;
      timers.delete(due[0]);
      due[1].fn();
    }
    t = end;
  };
  return { p, out, advance, o, timers };
}
const space = { id: 'k-Space', code: 'Space', kind: 'key', repeat: true };
const keyA = { id: 'k-KeyA', code: 'KeyA', kind: 'key', repeat: false };
const keyB = { id: 'k-KeyB', code: 'KeyB', kind: 'key', repeat: false };
const bs = { id: 'k-Backspace', code: 'Backspace', kind: 'key', repeat: true };
const ctrl = { id: 'm-ctrl', mod: 'ctrl', kind: 'mod' };

test('Space held: its finger moves the pointer, others are handed over, and no space is sent', () => {
  const { p, out, advance } = pad('space');
  p.down(1, space, 200, 500);
  advance(SK.REPEAT_DELAY_MS - 1);
  assert.deepEqual(out, []);
  advance(1000);
  assert.deepEqual(out, ['pad true']); // and it does not repeat
  p.move(1, 204, 500); // it trembles
  p.move(1, 210, 500);
  p.move(1, 215, 497);
  assert.deepEqual(out, ['pad true', 'slide 5,-3']);
  out.length = 0;
  p.down(2, keyA, 100, 400);
  p.move(1, 218, 497); // trembles again while the other finger taps
  assert.deepEqual(out, ['gesture 2']);
  p.up(2);
  p.up(1);
  assert.deepEqual(out, ['gesture 2', 'pad false']);
  out.length = 0;
  p.down(3, keyA, 100, 400); p.up(3, 100, 400); // keys again
  assert.deepEqual(out, ['key k-KeyA']);
});

test('Space held: a tap is a space, and the finger taken away or a reset ends the hold', () => {
  const { p, out, advance } = pad('space');
  p.down(1, space, 0, 0); advance(200); p.up(1, 0, 0);
  assert.deepEqual(out, ['key k-Space']);
  for (const end of [() => p.cancel(1), () => p.reset()]) {
    out.length = 0;
    p.down(1, space, 0, 0); advance(SK.REPEAT_DELAY_MS); end();
    assert.deepEqual(out, ['pad true', 'pad false']);
  }
  out.length = 0;
  p.down(1, bs, 0, 0); advance(SK.REPEAT_DELAY_MS); p.up(1); // the other keys repeat
  assert.deepEqual(out, ['repeat k-Backspace']);
});

test('sliding off a key hands the finger over instead of sending the key', () => {
  const { p, out, advance } = pad('slide');
  p.down(1, keyA, 100, 400); p.move(1, 110, 405); p.up(1, 110, 405); // a tap that slipped
  assert.deepEqual(out, ['key k-KeyA']);
  out.length = 0;
  advance(1000);
  p.down(1, keyA, 100, 400); advance(120); p.move(1, 112, 412); p.move(1, 150, 420); p.up(1, 150, 420);
  assert.deepEqual(out, ['gesture 1 slid']);
  assert.equal(p.size(), 0);
  // a modifier too: no long press later
  out.length = 0;
  p.down(1, ctrl, 0, 0); p.move(1, 30, 0); advance(5000);
  assert.deepEqual(out, ['gesture 1 slid']);
  // from between two keys
  out.length = 0;
  p.down(1, null, 0, 0); p.move(1, 30, 0);
  assert.deepEqual(out, ['gesture 1 slid']);
  // a key that repeats already goes on, and Space repeats
  out.length = 0;
  p.down(1, bs, 0, 0); advance(SK.REPEAT_DELAY_MS); p.move(1, 60, 0); p.up(1, 60, 0);
  p.down(1, space, 0, 0); advance(SK.REPEAT_DELAY_MS); p.up(1, 0, 0);
  assert.deepEqual(out, ['repeat k-Backspace', 'repeat k-Space']);
});

test('sliding right after a key takes a longer way: a finger that slips while typing types', () => {
  const { p, out, advance } = pad('slide');
  for (let i = 0; i < 20; i++) { // two thumbs, each down before the other lifts, slipping 20 px
    p.down(i, i % 2 ? keyA : keyB, 0, 0); advance(40);
    if (i) p.up(i - 1, 12, 16);
    p.move(i, 12, 16); advance(40);
  }
  p.up(19, 12, 16);
  assert.equal(out.length, 20);
  assert.ok(out.every((l) => l.startsWith('key ')), out.join('; '));
  out.length = 0;
  p.down(1, keyA, 0, 0); p.move(1, 29, 0); // a real slide still works
  assert.deepEqual(out, ['gesture 1 slid']);
  // a while later, the short way again
  out.length = 0;
  advance(1000);
  p.down(1, keyA, 0, 0); p.move(1, 16, 0);
  assert.deepEqual(out, []); // it just touched
  advance(100); p.move(1, 15, 0);
  assert.deepEqual(out, []); // not far enough
  p.move(1, 16, 1);
  assert.deepEqual(out, ['gesture 1 slid']);
  // right after a key the long way is needed even when the finger rests for a moment first
  out.length = 0; advance(1000);
  p.down(1, keyA, 0, 0); advance(50); p.up(1, 0, 0); advance(50);
  p.down(2, keyB, 0, 0); advance(150); p.move(2, 20, 0); p.up(2, 20, 0);
  assert.deepEqual(out, ['key k-KeyA', 'key k-KeyB']);
});

test('sliding from a held key drags; lifted without a slide it is the key', () => {
  const { p, out, advance } = pad('slide');
  p.down(1, keyA, 0, 0); advance(SK.LONG_MS); p.up(1, 0, 0);
  assert.deepEqual(out, ['hold k-KeyA', 'key k-KeyA']);
  out.length = 0; advance(1000);
  p.down(1, keyA, 0, 0); advance(SK.LONG_MS); p.move(1, 27, 0);
  assert.deepEqual(out, ['hold k-KeyA']); // it may only tremble
  p.move(1, 28, 0);
  assert.deepEqual(out, ['hold k-KeyA', 'gesture 1 slid drag']);
  out.length = 0; advance(1000);
  p.down(1, keyA, 0, 0); advance(SK.LONG_MS - 1); p.move(1, 20, 0); advance(1000);
  assert.deepEqual(out, ['gesture 1 slid']);
});

test('sliding beside a held modifier: the modifier is neither sent alone nor on for the next key', () => {
  const { p, out, advance } = pad('slide');
  p.down(1, ctrl, 0, 0); advance(100);
  p.down(2, keyA, 100, 0); p.move(2, 130, 0); advance(1000);
  p.up(1, 0, 0);
  assert.deepEqual(out, ['gesture 2 slid']);
  out.length = 0;
  p.down(1, ctrl, 0, 0); advance(100); p.up(1, 0, 0); // and by itself as before
  assert.deepEqual(out, ['key m-ctrl']);
});

test('sliding with a mouse on the keys only types', () => {
  const { p, out, advance } = pad('slide');
  p.down(1, keyA, 0, 0, true); advance(2000); p.move(1, 80, 0); p.up(1, 80, 0);
  assert.deepEqual(out, ['key k-KeyA']);
});

test('a finger that slid off a key: lifting it is no click, and a held one drags', () => {
  let t = 0;
  const out = [];
  const tp = T.createTrackpad({ now: () => t, emit: (a) => out.push(a.t === 'move' ? `move ${a.dx},${a.dy}` : a.t === 'button' ? `b${a.b}` : a.t) });
  tp.down(1, 116, 100, 'slid'); tp.up(1);
  assert.deepEqual(out, []);
  tp.down(1, 116, 100, 'slid'); tp.move(1, 119, 101); tp.up(1); // it moves from the first pixel on
  assert.deepEqual(out, ['move 3,1']);
  out.length = 0;
  tp.down(1, 0, 0); tp.up(1); t += 100;
  tp.down(1, 16, 0, 'slid'); tp.move(1, 18, 0); tp.up(1); // not the second touch of a double click
  assert.deepEqual(out, ['b1', 'b0', 'move 2,0']);
  out.length = 0;
  tp.down(1, 0, 0, 'drag'); tp.move(1, 5, 0); tp.up(1);
  assert.deepEqual(out, ['b1', 'move 5,0', 'b0']);
  out.length = 0;
  tp.down(1, 0, 0, 'drag'); tp.down(2, 50, 0); // another finger lets go
  assert.deepEqual(out, ['b1', 'b0']);
  tp.up(1); tp.up(2);
  out.length = 0;
  tp.down(1, 0, 0, 'slid'); tp.down(2, 50, 0); tp.move(1, 0, 30); tp.move(2, 50, 30); tp.up(1); tp.up(2);
  assert.ok(out.length && out.every((l) => l === 'scroll'), out.join('; '));
});

test('a finger that may have slipped there (quiet): no tap clicks, and every slide is as usual', () => {
  let t = 0;
  const out = [];
  const tp = T.createTrackpad({ now: () => t, emit: (a) => out.push(a.t === 'move' ? `move ${a.dx},${a.dy}` : a.t === 'button' ? `b${a.b}` : a.t) });
  const is = (want, name) => { assert.deepEqual(out, want, name); out.length = 0; };
  const fingers = (n, dx, how) => {
    const ids = [...Array(n).keys()];
    for (const i of ids) tp.down(i, 50 * i, 0, how);
    for (let x = 4; x <= dx; x += 4) for (const i of ids) tp.move(i, 50 * i + x, 0);
    for (const i of ids) tp.up(i);
  };
  for (const n of [1, 2, 3]) { fingers(n, 0, 'quiet'); is([], n + ' tap'); t += 100; }
  fingers(2, 8, 'quiet'); is([], 'two fingers that hardly move');
  fingers(1, 0); is(['b1', 'b0'], 'a tap elsewhere'); t += 100;
  fingers(1, 0, 'quiet'); is([], 'not the second one of a double click'); t += 100;
  tp.down(1, 0, 0); tp.down(2, 50, 0, 'quiet'); tp.up(2); tp.up(1); is([], 'one of two');
  fingers(1, 0); is(['b1', 'b0'], 'over when every finger has lifted'); t += 1000;
  for (const n of [1, 2, 3, 4]) { // (two and three fingers: the pointer does not move first)
    fingers(n, 60); const usual = out.splice(0); t += 1000;
    assert.ok(usual.length);
    fingers(n, 60, 'quiet'); is(usual, n + ' slide'); t += 1000;
  }
});

test('after a slide a tap clicks for a moment; after a click only one at the same place; then the keys are keys', () => {
  let t = 0;
  const a = T.createAfterSlide({ now: () => t });
  assert.equal(a.takes(0, 0), false);
  a.lifted('slide', 0, 0, T.SLIDE_CLICK_PX - 1); // a finger that slipped while typing
  assert.equal(a.takes(0, 0), false);
  a.lifted('slide', 0, 0, T.SLIDE_CLICK_PX);
  t = T.AFTER_SLIDE_MS.normal;
  assert.equal(a.takes(300, 300), true);
  t++;
  assert.equal(a.takes(300, 300), false);
  assert.equal(a.left(), 0);
  a.lifted('click', 100, 100);
  assert.equal(a.takes(100 + T.AGAIN_PX, 100), true);
  assert.equal(a.again(), true);
  assert.equal(a.takes(100 + T.AGAIN_PX + 1, 100), false, 'another key right after a click is typing');
  t += T.AGAIN_MS + 1;
  assert.equal(a.takes(100, 100), false);
  assert.equal(a.again(), false);
  for (const held of [80, T.AGAIN_MS + 80]) { // the second touch, lifted soon or only after the time
    a.lifted('click', 100, 100);
    t += T.AGAIN_MS - 50;
    assert.equal(a.takes(110, 100), true);
    t += held;
    a.lifted('click', 110, 100);
    assert.equal(a.takes(110, 100), false, 'no third click: that is typing');
  }
  for (const end of [() => a.lifted('', 0, 0), () => a.end()]) {
    a.lifted('slide', 0, 0, Infinity);
    end();
    assert.equal(a.takes(0, 0), false);
  }
});

test('a page that hears of the lift late: what is left is counted from now, and a tap by the time of its finger', () => {
  let touch = 0, page = 760; // the finger lifted at 0
  const a = T.createAfterSlide({ now: () => touch, clock: () => page });
  a.lifted('slide', 0, 0, T.SLIDE_CLICK_PX);
  assert.equal(a.left(), T.AFTER_SLIDE_MS.normal - 760);
  touch = T.AFTER_SLIDE_MS.normal;
  page = touch + 760;
  assert.equal(a.left(), 0);
  assert.equal(a.takes(0, 0), true);
});

test('the long press on the video: a page that was busy hears of the finger that moved before it takes it for one', () => {
  const SK = require('../softkeys.js');
  let page = 0, due = null;
  const out = [];
  const r = T.createRecognizer({ emit: (a) => out.push(a), now: () => page,
    rest: (set, fn, ms) => SK.pressTimer(set, fn, () => page, ms, (f, d) => { due = { f, d }; return 1; }), clearTimer: () => { due = null; } });
  r.down(1, 100, 100, true, 0);
  page = due.d + 20;
  due.f();
  assert.deepEqual(out, []);
  r.move(1, 100, 160);
  assert.deepEqual([r.mode, out[0].b, due], ['drag', 1, null]); // a drag with the left button, no right click
});

test('the time after a slide is what was chosen, and "stay" lasts until it is ended', () => {
  let t = 0, keep = T.AFTER_SLIDE_MS.short;
  const a = T.createAfterSlide({ now: () => t, keep: () => keep });
  a.lifted('slide', 0, 0, 100);
  assert.equal(a.left(), 1200);
  t = 1201;
  assert.equal(a.takes(0, 0), false);
  keep = T.AFTER_SLIDE_MS.stay;
  a.lifted('slide', 0, 0, T.SLIDE_CLICK_PX - 1); // not for a slip
  assert.equal(a.takes(0, 0), false);
  a.lifted('slide', 0, 0, 100);
  for (const what of ['click', 'click', '', 'slide']) {
    a.lifted(what, 5, 5, 1);
    t += 1e6;
    assert.equal(a.takes(900, 900), true, what);
  }
  a.end();
  assert.equal(a.takes(0, 0), false);
});

test('beside a finger that moves the pointer, another one that taps clicks', () => {
  let t = 0, keys = true;
  const out = [];
  const tp = T.createTrackpad({ now: () => t, aside: (id) => keys && id === 2, emit: (a) => out.push(a.t === 'move' ? `move ${a.dx},${a.dy}` : a.t === 'button' ? `b${a.b}` : a.t) });
  const tap = (ms, dx) => { tp.down(2, 200, 0); tp.move(1, 21, 0); t += ms; if (dx) tp.move(2, 200 + dx, 0); tp.up(2); };
  tp.down(1, 0, 0, 'slid'); tp.move(1, 20, 0);
  out.length = 0;
  tap(100);
  assert.deepEqual(out, ['b1', 'b0']); // and the trembling of the first finger did not move the pointer before
  out.length = 0;
  tp.move(1, 25, 0); // it goes on, without a jump
  assert.deepEqual(out, ['move 4,0']);
  tp.move(1, 21, 0);
  out.length = 0;
  tap(T.MULTI_TAP_MS + 1); // rested, not tapped
  tap(100, T.TAP_SLOP + 1); // it moved
  assert.deepEqual(out, []);
  tp.down(2, 200, 0); tp.cancel(2); // taken away by the system
  tp.move(1, 60, 0); tp.up(1);
  assert.deepEqual(out, []);
  // the first finger goes before the second: nothing, and no click at the end
  tp.down(1, 0, 0, 'slid'); tp.down(2, 200, 0); tp.up(1); tp.up(2);
  assert.deepEqual(out, []);
  // a third finger: none of this
  tp.down(1, 0, 0, 'slid'); tp.down(2, 200, 0); tp.down(3, 300, 0); tp.up(3); tp.up(2); tp.up(1);
  assert.deepEqual(out, []);
  // two fingers that touch together are a right click as before
  tp.down(1, 0, 0); tp.down(2, 50, 0); tp.up(1); tp.up(2);
  assert.deepEqual(out, ['b2', 'b0']);
  // not on the trackpad itself
  keys = false;
  tp.down(1, 0, 0); tp.move(1, 20, 0);
  out.length = 0;
  tap(100);
  tp.up(1);
  assert.deepEqual(out, []);
});

test('sliding: flicks and the page keys keep their slides', () => {
  const { p, out } = pad('slide');
  const kana = F.rows().flat().find((k) => k.flick);
  p.down(1, kana, 100, 100); p.move(1, 60, 100); p.up(1, 60, 100);
  assert.ok(out.length && out.every((l) => !l.startsWith('gesture')), out.join('; '));
  out.length = 0;
  p.down(2, { id: 'p-num', kind: 'page', page: 'num' }, 0, 0); p.move(2, 80, 0); p.up(2, 80, 0);
  assert.deepEqual(out, ['key p-num']);
});

test('apart (the default): Space repeats, and a slide is a swipe or the key as before', () => {
  for (const face of [undefined, 'apart']) {
    const { p, out, advance } = pad(face);
    p.down(1, space, 0, 0); advance(SK.REPEAT_DELAY_MS); p.down(2, keyB, 0, 0); p.up(2, 0, 0); p.up(1, 0, 0);
    p.down(1, keyA, 0, 0); p.move(1, 60, 0); p.up(1, 60, 0);
    assert.deepEqual(out, ['repeat k-Space', 'key k-KeyB', 'key k-KeyA']);
  }
  const { p, out, advance } = pad('swipe');
  p.down(1, keyA, 0, 0); p.move(1, 60, 0); advance(200); p.up(1, 60, 0);
  assert.deepEqual(out, ['swipe start', 'swipe end']);
});

test('the placement: a low bar under the keys, the rest to the keys or to the video', () => {
  for (const [w, h, big] of [[390, 844, false], [390, 844, true], [390, 664, false], [669, 869, false], [820, 1180, true]]) {
    const s = L.fitStage(L.splitOf(null, true, 0.55, w, h), w, 16 / 9);
    const now = L.notebookLayout(s, w, 40, L.STRIP_H, big);
    assert.deepEqual(L.notebookLayout(s, w, 40, L.STRIP_H, big, null), now);
    const keys = L.notebookLayout(s, w, 40, L.STRIP_H, big, 'keys');
    const video = L.notebookLayout(s, w, 40, L.STRIP_H, big, 'video');
    for (const p of [keys, video]) {
      assert.equal(p.stage.top + p.stage.height, p.bar.top);
      assert.equal(p.bar.top + p.bar.height, p.strip.top);
      assert.equal(p.strip.top + p.strip.height, p.keyboard.top);
      assert.equal(p.keyboard.top + p.keyboard.height, p.pad.top);
      assert.equal(p.pad.top + p.pad.height, h);
      assert.ok(p.pad.height >= L.PAD_SLIM && p.stage.height >= now.stage.height, `${w}x${h}`);
    }
    assert.ok(keys.keyboard.rowH > now.keyboard.rowH, `${w}x${h}: ${keys.keyboard.rowH}`);
    assert.ok(video.stage.height > now.stage.height && video.stage.height >= keys.stage.height, `${w}x${h}`);
    assert.equal(video.pad.height, L.PAD_SLIM);
    // nothing under the keys: they are at least as high as over the low bar, and only the gap is left
    for (const lost of [4, 34]) {
      const none = L.notebookLayout(s, w, 40, L.STRIP_H, big, 'none', lost);
      assert.ok(none.padGone && !keys.padGone && !video.padGone && !now.padGone);
      assert.equal(none.pad.height, lost);
      assert.equal(none.pad.top + none.pad.height, h);
      assert.equal(none.stage.top + none.stage.height, none.bar.top);
      assert.ok(none.keyboard.rowH >= keys.keyboard.rowH && none.stage.height >= keys.stage.height, `${w}x${h}`);
      assert.ok(none.keyboard.height + none.stage.height > keys.keyboard.height + keys.stage.height, `${w}x${h}`);
    }
    // the home indicator takes nothing from the low bar
    for (const s2 of ['keys', 'video']) {
      const p = L.notebookLayout(s, w, 40, L.STRIP_H, big, s2, 12);
      assert.ok(p.pad.height >= L.PAD_SLIM + 12 && p.pad.top + p.pad.height === h, `${w}x${h} ${s2}`);
    }
    assert.deepEqual(L.notebookLayout(s, w, 40, L.STRIP_H, big, null, 12), now);
  }
  // the bottom part cannot cross a fold
  const seg0 = L.splitOf([{ left: 0, top: 0, width: 390, height: 400 }, { left: 0, top: 420, width: 390, height: 500 }], false, 0, 390, 920);
  const q = L.notebookLayout(seg0, 390, 40, L.STRIP_H, false, 'none', 20);
  assert.equal(q.stage.height, 400);
  assert.ok(q.padGone && q.keyboard.rowH === L.KEY_ROW_TALL && q.pad.height >= 20, 'the keys take what they can');
  // ... and where they leave room for a whole trackpad below it, that is one
  const tall = L.splitOf([{ left: 0, top: 0, width: 390, height: 400 }, { left: 0, top: 420, width: 390, height: 620 }], false, 0, 390, 1040);
  const r = L.notebookLayout(tall, 390, 40, L.STRIP_H, false, 'none', 20);
  assert.ok(!r.padGone && r.pad.height >= L.PAD_MIN + 20, JSON.stringify(r.pad));
  const seg = L.splitOf([{ left: 0, top: 0, width: 390, height: 400 }, { left: 0, top: 420, width: 390, height: 500 }], false, 0, 390, 920);
  const p = L.notebookLayout(seg, 390, 40, L.STRIP_H, false, 'video');
  assert.equal(p.stage.height, 400);
  assert.equal(p.bar.top, 420);
  assert.equal(p.pad.top + p.pad.height, 920);
});
