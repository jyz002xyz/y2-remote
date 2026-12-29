// Unit tests for web/touch.js (touch gesture recognition). Run: node --test web/test/*.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const T = require('../touch.js');

// A recognizer whose time and timers are advanced by hand
function setup() {
  const out = [];
  let t = 1000;
  const timers = new Map();
  let nextId = 1;
  const r = T.createRecognizer({
    emit: (a) => out.push(a),
    now: () => t,
    setTimer: (fn, ms) => { const id = nextId++; timers.set(id, { fn, at: t + ms }); return id; },
    clearTimer: (id) => timers.delete(id),
  });
  const advance = (ms) => {
    t += ms;
    for (const [id, tm] of [...timers]) {
      if (tm.at <= t) { timers.delete(id); tm.fn(); }
    }
  };
  const buttons = () => out.filter((a) => a.t === 'button').map((a) => `${a.b}@${Math.round(a.x)},${Math.round(a.y)}`);
  return { r, out, advance, buttons };
}

test('one-finger tap: left click when the finger lifts (at the touch point)', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true);
  assert.deepEqual(buttons(), [], 'nothing is sent on touch');
  advance(80);
  r.move(1, 104, 103); // within TAP_SLOP
  r.up(1, 104, 103);
  assert.deepEqual(buttons(), ['1@100,100', '0@100,100']);
  assert.equal(r.held, 0);
});

test('one-finger double tap: the second tap presses at the first position on touch', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true); advance(60); r.up(1, 100, 100);
  advance(120);
  r.down(2, 112, 95, true); // offset within 30 px
  assert.deepEqual(buttons(), ['1@100,100', '0@100,100', '1@100,100'], 'the second press comes on touch, at the first position');
  advance(60);
  r.up(2, 112, 95);
  assert.deepEqual(buttons().slice(3), ['0@100,100']);
});

test('double tap too slow or too far apart: separate taps', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true); advance(60); r.up(1, 100, 100);
  advance(T.DOUBLE_TAP_MS + 50);
  r.down(2, 100, 100, true);
  assert.equal(buttons().length, 2, 'timed out: nothing is sent on touch');
  r.up(2, 100, 100);
  r.down(3, 200, 200, true); // quick but far apart
  assert.equal(buttons().length, 4);
  r.up(3, 200, 200);
  assert.deepEqual(buttons().slice(4), ['1@200,200', '0@200,200']);
});

test('one-finger drag: press at the touch point when it starts moving, release where it lifts', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 100, true);
  r.move(1, 100, 120);
  assert.deepEqual(buttons(), ['1@100,100']);
  r.move(1, 100, 150);
  r.up(1, 100, 160);
  assert.deepEqual(buttons(), ['1@100,100', '0@100,160']);
  assert.equal(out.filter((a) => a.t === 'move').length, 2);
});

test('long press: right click; later moves and the lift send nothing', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 50, 60, true);
  advance(T.LONG_PRESS_MS - 1);
  assert.deepEqual(buttons(), []);
  advance(2);
  assert.deepEqual(buttons(), ['2@50,60', '0@50,60']);
  r.move(1, 90, 90);
  r.up(1, 90, 90);
  assert.equal(buttons().length, 2);
});

test('long press on a busy page: the lift is handled before the timer, and the times of the events tell', () => {
  const run = (from, to, prefs) => {
    const out = [];
    // The timer never fires, and to the clock of the page both events come at the same moment
    const r = T.createRecognizer({ emit: (a) => out.push(a), now: () => 1000, setTimer: () => 1, clearTimer: () => {}, ...prefs });
    r.down(1, 50, 60, true, from);
    r.up(1, 52, 61, to);
    assert.equal(r.mode, 'idle');
    assert.equal(r.held, 0);
    r.down(2, 50, 60, true, to && to + 100); // after a long press this is no second tap
    return out.filter((a) => a.t === 'button').map((a) => `${a.b}@${a.x},${a.y}`).join(' ');
  };
  const choice = (v) => ({ pref: (k) => (k === 'long_press' ? v : 'middle') });
  assert.equal(run(200, 200 + T.LONG_PRESS_MS), '2@50,60 0@50,60');
  assert.equal(run(200, 200 + T.LONG_PRESS_MS - 1), '1@50,60 0@50,60 1@50,60', 'shorter: a tap');
  assert.equal(run(200, 900, choice('middle')), '4@50,60 0@50,60');
  assert.equal(run(200, 900, choice('none')), '1@50,60 0@50,60 1@50,60', 'set to nothing: a tap');
  assert.equal(run(undefined, undefined), '1@50,60 0@50,60 1@50,60', 'without times: as the timer says');
});

test('double tap on a busy page: the times of the events count, not when they are handled', () => {
  const run = (gap, late) => {
    let t = 1000;
    const out = [];
    const r = T.createRecognizer({ emit: (a) => out.push(a), now: () => t, setTimer: () => 1, clearTimer: () => {} });
    r.down(1, 100, 100, true, 200);
    r.up(1, 100, 100, 260);
    t += late;
    r.down(2, 105, 100, true, 260 + gap);
    return r.mode;
  };
  assert.equal(run(T.DOUBLE_TAP_MS + 50, 0), 'pending', 'two slow taps handled at once are no double tap');
  assert.equal(run(120, 900), 'dtap', 'a double tap whose second half is handled late is one');
});

test('two-finger tap: right click when the last finger lifts (at the fingers\' center)', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true);
  r.down(2, 200, 100, false);
  advance(100);
  r.up(1, 100, 100);
  assert.deepEqual(buttons(), [], 'nothing is sent when the first finger lifts');
  r.up(2, 200, 100);
  assert.deepEqual(buttons(), ['2@150,100', '0@150,100']);
});

test('three-finger tap: middle click', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true);
  r.down(2, 200, 100, false);
  r.down(3, 150, 200, false);
  advance(100);
  r.up(1, 100, 100); r.up(2, 200, 100); r.up(3, 150, 200);
  assert.deepEqual(buttons(), ['4@150,133', '0@150,133']);
});

test('two or three fingers held long are not a tap', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true);
  r.down(2, 200, 100, false);
  advance(T.MULTI_TAP_MS + 50);
  r.up(1, 100, 100); r.up(2, 200, 100);
  assert.deepEqual(buttons(), []);
});

test('two-finger drag: scroll (center movement); fingers spreading midway do not zoom', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 300, true);
  r.down(2, 200, 300, false);
  r.move(1, 100, 285); r.move(2, 200, 285); // center moves 15 px up
  r.move(1, 100, 250); r.move(2, 240, 250); // fingers spread by 40% (ignored, already decided)
  r.up(1, 100, 250); r.up(2, 240, 250);
  const sc = out.filter((a) => a.t === 'scroll');
  assert.ok(sc.length >= 2);
  const total = sc.reduce((s, a) => s + a.dy, 0);
  assert.equal(Math.round(total), -50, 'total vertical movement of the center (300 -> 250)');
  assert.equal(out.filter((a) => a.t === 'view' || a.t === 'viewStart').length, 0);
  assert.deepEqual(buttons(), []);
});

test('pinch: zoom ratio; the center drifting midway does not scroll', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 300, true);
  r.down(2, 200, 300, false);
  r.move(2, 220, 300); // distance 100 -> 120 (20%)
  assert.equal(out.filter((a) => a.t === 'viewStart').length, 1);
  r.move(1, 100, 380); r.move(2, 300, 380); // the center moves a lot
  const v = out.filter((a) => a.t === 'view').pop();
  assert.ok(Math.abs(v.ratio - 2) < 1e-9, `ratio ${v.ratio}`);
  assert.equal(v.cx0, 150);
  assert.equal(v.dy, 80);
  assert.equal(out.filter((a) => a.t === 'scroll').length, 0);
  r.up(1, 100, 380); r.up(2, 300, 380);
  assert.deepEqual(buttons(), []);
});

test('three-finger drag: pan (ratio 1)', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 100, true); r.down(2, 200, 100, false); r.down(3, 150, 200, false);
  for (const [id, x, y] of [[1, 100, 130], [2, 200, 130], [3, 150, 230]]) r.move(id, x, y);
  const v = out.filter((a) => a.t === 'view').pop();
  assert.equal(v.ratio, 1);
  assert.equal(Math.round(v.dy), 30);
  r.up(1, 0, 0); r.up(2, 0, 0); r.up(3, 0, 0);
  assert.deepEqual(buttons(), []);
});

test('a second finger during a drag releases the left button and nothing happens until all fingers lift', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 100, true);
  r.move(1, 100, 140);
  assert.equal(r.held, 1);
  r.down(2, 300, 300, false);
  assert.equal(r.held, 0);
  assert.deepEqual(buttons(), ['1@100,100', '0@100,140']);
  r.move(1, 100, 200); r.move(2, 300, 400);
  r.up(2, 300, 400); r.up(1, 100, 200);
  assert.deepEqual(buttons(), ['1@100,100', '0@100,140'], 'nothing is sent afterwards');
  assert.equal(out.filter((a) => a.t === 'scroll').length, 0);
  // The next tap works normally
  r.down(3, 50, 50, true); r.up(3, 50, 50);
  assert.deepEqual(buttons().slice(2), ['1@50,50', '0@50,50']);
});

test('a second finger during a drag after a double tap: released and finished', () => {
  const { r, advance } = setup();
  r.down(1, 100, 100, true); advance(50); r.up(1, 100, 100); advance(100);
  r.down(2, 100, 100, true);
  assert.equal(r.held, 1);
  r.down(3, 200, 200, false);
  assert.equal(r.held, 0);
});

test('a missed finger still tracked is reset by the next first finger (isPrimary)', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 100, true);
  r.move(1, 100, 150); // pointerup was missed during a drag (left button held)
  r.down(7, 300, 300, true);
  assert.deepEqual(out.filter((a) => a.t === 'reset').map((a) => a.reason), ['stale pointer']);
  assert.equal(r.held, 0, 'the press is released by the caller\'s release_all');
  r.up(7, 300, 300);
  assert.deepEqual(buttons().slice(1), ['1@300,300', '0@300,300']);
  assert.equal(r.count, 0);
});

test('pointercancel: releases the pressed button and sends no click', () => {
  const { r, buttons } = setup();
  r.down(1, 100, 100, true);
  r.cancel(1);
  assert.deepEqual(buttons(), [], 'a cancel during a tap does not click');
  r.down(2, 100, 100, true);
  r.move(2, 100, 140);
  r.cancel(2);
  assert.deepEqual(buttons(), ['1@100,100', '0@100,140']);
  assert.equal(r.held, 0);
  assert.equal(r.mode, 'idle');
});

test('lifting one finger during a two-finger scroll: the remaining finger does nothing', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 300, true); r.down(2, 200, 300, false);
  r.move(1, 100, 280); r.move(2, 200, 280);
  const n = out.filter((a) => a.t === 'scroll').length;
  r.up(1, 100, 280);
  r.move(2, 200, 100);
  assert.equal(out.filter((a) => a.t === 'scroll').length, n);
  r.up(2, 200, 100);
  assert.deepEqual(buttons(), []);
});

// ---- Gesture settings ----
function withPrefs(create, prefs) {
  const out = [];
  let t = 1000;
  const timers = [];
  const r = create({ emit: (a) => out.push(a), now: () => t, setTimer: (fn, ms) => timers.push({ fn, at: t + ms }),
    clearTimer: (id) => { if (id) timers[id - 1] = null; }, pref: (k) => T.prefValue(prefs, k) });
  const wait = (ms) => { t += ms; timers.forEach((x, i) => { if (x && x.at <= t) { timers[i] = null; x.fn(); } }); };
  const text = () => out.map((a) => (a.t === 'button' ? `b${a.b}` : a.t === 'gesture' ? a.action : a.t));
  return { r, wait, text };
}
const tap3 = (r) => { for (const id of [1, 2, 3]) r.down(id, 100 * id, 100, id === 1); for (const id of [1, 2, 3]) r.up(id, 100 * id, 100); };

test('cleanPrefs keeps only known settings and values that differ from the defaults', () => {
  assert.deepEqual(T.cleanPrefs({ tap3: 'none', swipe_up: 'overview', long_press: 'keyboard', x: '1', scroll_wide: 2, __proto__: { swipe_down: 'hud' } }), { tap3: 'none' });
  for (const bad of [null, undefined, 'x', 3, []]) assert.deepEqual(T.cleanPrefs(bad), {});
  for (const [k, values] of Object.entries(T.GESTURE_CHOICES)) {
    assert.equal(T.prefValue({}, k), values[0]);
    assert.equal(T.prefValue(undefined, k), values[0]);
    assert.equal(new Set(values).size, values.length, k);
  }
});

test('three-finger tap: the chosen action, on the video and on the trackpad', () => {
  for (const create of [T.createRecognizer, T.createTrackpad]) {
    for (const [value, want] of [[undefined, ['b4', 'b0']], ['right', ['b2', 'b0']], ['hud', ['hud']], ['none', []]]) {
      const { r, text } = withPrefs(create, value ? { tap3: value } : {});
      tap3(r);
      assert.deepEqual(text(), want, `${create.name} ${value}`);
      assert.equal(r.held, 0);
    }
  }
});

test('long press: middle click, or nothing (then it is a tap, or the start of a drag)', () => {
  let s = withPrefs(T.createRecognizer, { long_press: 'middle' });
  s.r.down(1, 100, 100, true); s.wait(T.LONG_PRESS_MS + 10); s.r.up(1, 100, 100);
  assert.deepEqual(s.text(), ['b4', 'b0']);
  s = withPrefs(T.createRecognizer, { long_press: 'none' });
  s.r.down(1, 100, 100, true); s.wait(T.LONG_PRESS_MS + 10);
  assert.deepEqual(s.text(), []);
  s.r.up(1, 100, 100);
  assert.deepEqual(s.text(), ['b1', 'b0']);
  s = withPrefs(T.createRecognizer, { long_press: 'none' });
  s.r.down(1, 100, 100, true); s.wait(2000); s.r.move(1, 150, 100); s.r.up(1, 150, 100);
  assert.deepEqual(s.text(), ['b1', 'move', 'b0']);
});

test('whatever the settings are, one and two fingers still click, right-click and scroll', () => {
  const all = Object.fromEntries(Object.entries(T.GESTURE_CHOICES).map(([k, v]) => [k, v.includes('none') ? 'none' : v[1]]));
  for (const create of [T.createRecognizer, T.createTrackpad]) {
    const { r, wait, text } = withPrefs(create, all);
    r.down(1, 100, 100, true); r.up(1, 100, 100);
    wait(1000);
    r.down(1, 100, 100, true); r.down(2, 200, 100, false); r.up(1, 100, 100); r.up(2, 200, 100);
    assert.deepEqual(text(), ['b1', 'b0', 'b2', 'b0'], create.name);
    wait(1000);
    r.down(1, 100, 100, true); r.down(2, 200, 100, false); r.move(1, 100, 150); r.move(2, 200, 150);
    assert.equal(text().at(-1), 'scroll', create.name);
  }
});

test('reset: back to the initial state (when the page is hidden and the like)', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true);
  r.reset();
  advance(T.LONG_PRESS_MS + 10);
  assert.deepEqual(buttons(), [], 'the long-press timer stops too');
  assert.equal(r.count, 0);
});
