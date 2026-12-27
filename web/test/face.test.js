// Unit tests for the keys that are the trackpad too (2026-12-28): the hold of Space and the slides on the keys
// (web/softkeys.js createKeyPad, face) and the placement (web/layout.js notebookLayout, slim).
// Run: node --test web/test/face.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const L = require('../layout.js');
const SK = require('../softkeys.js');
const F = require('../flick.js');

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
      out.push(a.t === 'gesture' ? `gesture ${a.ids.join(',')}${a.slid ? ' slid' : ''}` : a.t === 'pad' ? `pad ${a.on}`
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
  p.down(1, keyA, 100, 400); p.move(1, 112, 412); p.move(1, 150, 420); p.up(1, 150, 420);
  assert.deepEqual(out, ['gesture 1 slid']);
  assert.equal(p.size(), 0);
  // a modifier too: no long press later
  out.length = 0;
  p.down(1, ctrl, 0, 0); p.move(1, 30, 0); advance(5000);
  assert.deepEqual(out, ['gesture 1 slid']);
  // a key that repeats already goes on, and Space repeats
  out.length = 0;
  p.down(1, bs, 0, 0); advance(SK.REPEAT_DELAY_MS); p.move(1, 60, 0); p.up(1, 60, 0);
  p.down(1, space, 0, 0); advance(SK.REPEAT_DELAY_MS); p.up(1, 0, 0);
  assert.deepEqual(out, ['repeat k-Backspace', 'repeat k-Space']);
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
  }
  // the bottom part cannot cross a fold
  const seg = L.splitOf([{ left: 0, top: 0, width: 390, height: 400 }, { left: 0, top: 420, width: 390, height: 500 }], false, 0, 390, 920);
  const p = L.notebookLayout(seg, 390, 40, L.STRIP_H, false, 'video');
  assert.equal(p.stage.height, 400);
  assert.equal(p.bar.top, 420);
  assert.equal(p.pad.top + p.pad.height, 920);
});
