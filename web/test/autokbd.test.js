// Unit tests for the own keyboard that comes and goes by itself (web/autokbd.js).
// Run: node --test web/test/autokbd.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const A = require('../autokbd.js');

function rig(on = true) {
  let t = 100000, due = null;
  const r = { open: false, did: [] };
  r.a = A.create({
    show: () => { if (r.room === false) return false; r.open = true; r.did.push('show'); return true; },
    hide: () => { r.open = false; r.did.push('hide'); },
    isOpen: () => r.open,
    busy: () => !!r.busy,
    now: () => t,
    setTimer: (fn, ms) => { due = { fn, at: t + ms }; return 1; },
    clearTimer: () => { due = null; },
  });
  r.wait = (ms) => { t += ms; if (due && due.at <= t) { const f = due.fn; due = null; f(); } };
  r.tapField = () => { r.a.tap(); r.wait(150); r.a.field(true); r.wait(A.AGAIN_MS - 150); };
  r.a.enable(on);
  return r;
}

test('a tap into a text field opens it, and leaving the field closes it a moment later', () => {
  const r = rig();
  r.tapField();
  assert.deepEqual(r.did, ['show']);
  r.a.field(false);
  r.wait(A.HIDE_MS - 1);
  assert.deepEqual(r.did, ['show']);
  r.wait(1);
  assert.deepEqual(r.did, ['show', 'hide']);
});

test('from one field to the next it stays open', () => {
  const r = rig();
  r.tapField();
  r.a.field(false); r.wait(200); r.a.field(true);
  r.wait(5000);
  assert.deepEqual(r.did, ['show']);
});

test('a field that takes the focus by itself does not open it', () => {
  const r = rig();
  r.a.field(true);
  r.a.field(false);
  r.a.tap(); r.wait(A.ASK_MS + 1); r.a.field(true);
  assert.deepEqual(r.did, []);
});

test('a tap in the field that has the focus already opens it, unless the field loses the focus or it was closed by hand', () => {
  const r = rig();
  r.a.field(true); // from before the connection
  r.a.tap(); r.wait(A.STAY_MS - 1);
  assert.deepEqual(r.did, []);
  r.wait(1);
  assert.deepEqual(r.did, ['show']);
  r.open = false; r.a.byHand(false);
  r.a.tap(); r.wait(5000);
  assert.deepEqual(r.did, ['show']);
  const s = rig();
  s.a.field(true); s.a.tap(); s.wait(300); s.a.field(false); s.wait(5000); // the tap was elsewhere
  s.a.tap(); s.wait(5000); // no field has the focus
  s.a.field(true); s.a.tap(); s.a.key(); s.wait(5000); // a physical keyboard
  assert.deepEqual(s.did, []);
  const u = rig();
  u.tapField(); u.a.tap(); u.a.field(false); u.a.tap(); u.wait(A.HIDE_MS); // a tap does not keep it open
  assert.deepEqual(u.did, ['show', 'hide']);
});

test('opened by hand, it is left alone; closed by hand, it stays closed until another field', () => {
  const r = rig();
  r.open = true; r.a.byHand(true);
  r.tapField(); r.a.field(false); r.wait(5000);
  assert.deepEqual(r.did, []);
  r.open = false; r.a.byHand(false);
  r.tapField();
  assert.deepEqual(r.did, ['show']);
  r.open = false; r.a.byHand(false);
  r.a.tap(); r.a.field(true); // told again about the same field
  assert.deepEqual(r.did, ['show']);
  r.a.field(false); r.tapField();
  assert.deepEqual(r.did, ['show', 'show']);
  // what it opened and the person then opened again is the person's
  r.a.byHand(true); r.a.field(false); r.wait(5000);
  assert.deepEqual(r.did, ['show', 'show']);
});

test('a physical keyboard closes it and keeps it closed until it is opened by hand', () => {
  const r = rig();
  r.tapField();
  r.a.key();
  assert.deepEqual(r.did, ['show', 'hide']);
  r.a.field(false); r.tapField();
  r.a.key();
  assert.deepEqual(r.did, ['show', 'hide']);
  r.a.byHand(true); r.a.byHand(false); r.a.field(false); r.tapField();
  assert.deepEqual(r.did, ['show', 'hide', 'show']);
  const s = rig(); // opened by hand: a key does not close it
  s.open = true; s.a.byHand(true); s.a.key();
  assert.deepEqual(s.did, []);
});

test('it does not close under the fingers, and where it had no room there is nothing to close', () => {
  const r = rig();
  r.tapField();
  r.a.field(false);
  r.wait(500); r.a.typing();
  r.wait(200); // HIDE_MS after leaving
  r.wait(1000); r.a.typing();
  r.wait(800); r.wait(1199);
  assert.deepEqual(r.did, ['show']);
  r.wait(1);
  assert.deepEqual(r.did, ['show', 'hide']);
  const s = rig();
  s.room = false;
  s.tapField(); s.a.field(false); s.wait(5000);
  assert.deepEqual(s.did, []);
});

test('nothing moves while a second tap can still come or a finger is down', () => {
  const r = rig();
  r.a.tap(); r.wait(150); r.a.field(true); r.wait(A.AGAIN_MS - 151);
  assert.deepEqual(r.did, []);
  r.busy = true; // the second touch, which drags to select
  r.wait(1); r.wait(2000);
  assert.deepEqual(r.did, []);
  r.busy = false; r.wait(A.BUSY_MS);
  assert.deepEqual(r.did, ['show']);
  r.a.field(false);
  r.busy = true; r.wait(A.HIDE_MS); r.wait(2000);
  assert.deepEqual(r.did, ['show']);
  r.busy = false; r.wait(A.BUSY_MS);
  assert.deepEqual(r.did, ['show', 'hide']);
  const c = rig(); // a tap just before it would close
  c.tapField(); c.wait(1000);
  assert.deepEqual(c.did, ['show']);
  c.a.field(false); c.wait(A.HIDE_MS - 100); c.a.tap(); c.wait(A.AGAIN_MS - 1);
  assert.deepEqual(c.did, ['show']);
  c.wait(1);
  assert.deepEqual(c.did, ['show', 'hide']);
  const s = rig(); // the field lost the focus meanwhile
  s.a.tap(); s.a.field(true); s.wait(100); s.a.field(false); s.wait(5000);
  assert.deepEqual(s.did, []);
});

test('connected again, an old text field is forgotten', () => {
  const r = rig();
  r.a.field(true); // lost while the connection was away
  r.a.again();
  r.a.tap(); r.wait(5000);
  assert.deepEqual(r.did, []);

  const open = rig(); // open for a field that the host does not name again
  open.tapField(); open.a.again(); open.wait(5000);
  assert.deepEqual(open.did, ['show', 'hide']);

  const still = rig(); // and one that it names again
  still.tapField(); still.a.again(); still.wait(100); still.a.field(true); still.wait(5000);
  assert.deepEqual(still.did, ['show']);
});

test('a tap right after the page moved by itself is dropped, with its click', () => {
  // The host can choose when the page moves: long enough for a person to see it and aim again. The rest uses the name only
  assert.ok(A.SETTLE_MS >= 400, `SETTLE_MS is ${A.SETTLE_MS}`);
  let t = 1000;
  const drawn = [];
  const g = A.createGuard({ now: () => t, drawn: (fn) => drawn.push(fn) });
  assert.equal(g.drops('pointerdown', 1, t, false), false);
  g.moved('all');
  assert.equal(g.drops('pointerup', 1, t, false), false, 'a finger that was down before goes on');
  t += 5000;
  assert.equal(g.drops('pointerdown', 2, t, false), true, 'nothing of it could be seen yet');
  drawn.shift()();
  assert.equal(g.drops('pointerdown', 2, t + A.SETTLE_MS - 1, false), true);
  const early = t + 10;
  t += A.SETTLE_MS;
  assert.equal(g.drops('pointerdown', 3, t, false), false, 'the next one counts');
  assert.equal(g.drops('pointerdown', 6, early, false), true, 'the page was busy and gets to it only now');
  for (const type of ['pointermove', 'pointerup', 'click']) assert.equal(g.drops(type, 2, t, false), true, type);
  assert.equal(g.drops('pointerdown', 2, t, false), false, 'the number is used again');

  g.moved('all'); // the keyboard goes again: the same as the first time, in the bar too
  for (const inBar of [false, true]) assert.equal(g.drops('pointerdown', 7, t, inBar), true, `not drawn, bar ${inBar}`);
  drawn.shift()();
  for (const inBar of [false, true]) assert.equal(g.drops('pointerdown', 7, t + A.SETTLE_MS - 1, inBar), true, `just drawn, bar ${inBar}`);
  t += A.SETTLE_MS;
  for (const inBar of [false, true]) assert.equal(g.drops('pointerdown', 7, t, inBar), false, `long drawn, bar ${inBar}`);

  g.moved('bar');
  assert.equal(g.drops('pointerdown', 4, t, false), false, 'only the bar moved');
  assert.equal(g.drops('pointerdown', 5, t, true), true);
  g.moved('bar'); // again before it was drawn
  drawn.shift()();
  t += A.SETTLE_MS;
  assert.equal(g.drops('pointerdown', 5, t, true), true, 'the second change was not seen yet');
  drawn.shift()();
  assert.equal(g.drops('pointerdown', 5, t + A.SETTLE_MS, true), false);
});

test('a long time without drawing does not use up the guard, however much changed in it', () => {
  for (const kinds of [['all'], ['all', 'all'], ['bar', 'all'], ['all', 'bar'], ['bar', 'all', 'bar', 'all']]) {
    let t = 1000, draws = [];
    const g = A.createGuard({ now: () => t, drawn: (f) => draws.push(f) });
    const draw = () => { for (const f of draws.splice(0)) f(); };
    for (const k of kinds) { g.moved(k); t += 700; }
    t += 600000; // the page was in the background
    draw();
    for (const inBar of [false, true]) {
      assert.equal(g.drops('pointerdown', 1, t + A.SETTLE_MS - 1, inBar), true, `${kinds}: back again, bar ${inBar}`);
      assert.equal(g.drops('pointerdown', 1, t + A.SETTLE_MS, inBar), false, `${kinds}: a moment later, bar ${inBar}`);
    }
    t += 500;
    g.moved('all');
    t += 32;
    draw();
    for (const inBar of [false, true]) assert.equal(g.drops('pointerdown', 1, t + 300, inBar), true, `${kinds}: the next change, bar ${inBar}`);
  }
});

test('what was dropped before a long time without drawing keeps its time', () => {
  for (const before of [300, 1500, 2100, 2700]) { // changes that are drawn, one after the other, and then one that is not
    for (const away of [7000, 600000]) {
      let t = 1000, draws = [];
      const g = A.createGuard({ now: () => t, drawn: (f) => draws.push(f) });
      const draw = () => { for (const f of draws.splice(0)) f(); };
      for (let i = 0; i < before; i += 300) { g.moved('all'); t += 32; draw(); t += 268; }
      g.moved('all');
      t += away;
      draw();
      const what = `${before} ms of changes, ${away} ms away`;
      for (const inBar of [false, true]) assert.equal(g.drops('pointerdown', 1, t + A.SETTLE_MS - 1, inBar), true, `${what}: back again, bar ${inBar}`);
      t += 1000;
      g.moved('all');
      t += 32;
      draw();
      for (const inBar of [false, true]) assert.equal(g.drops('pointerdown', 1, t + 300, inBar), true, `${what}: the next change, bar ${inBar}`);
    }
  }
});

test('a shorter time without drawing counts on top of what was dropped before it', () => {
  let t = 1000, draws = [];
  const g = A.createGuard({ now: () => t, drawn: (f) => draws.push(f) });
  const draw = () => { for (const f of draws.splice(0)) f(); };
  for (let i = 0; i < 9; i++) { g.moved('all'); t += 32; draw(); t += 268; } // 2.7 seconds
  g.moved('all');
  t += 1500;
  draw();
  assert.equal(g.drops('pointerdown', 1, t + 100, false), false, 'all the time is used up');
  t += 10000;
  g.moved('all');
  t += 32;
  draw();
  assert.equal(g.drops('pointerdown', 1, t + 300, false), true, 'and is there again later');
});

test('several changes in one time without drawing, after others: the guard goes on', () => {
  let t = 1000, draws = [];
  const g = A.createGuard({ now: () => t, drawn: (f) => draws.push(f) });
  const draw = () => { for (const f of draws.splice(0)) f(); };
  g.moved('all');
  t += 32;
  draw();
  t += 100; // still dropping
  g.moved('all');
  t += 500;
  g.moved('all');
  t += 1500;
  draw();
  t += 20000;
  g.moved('all');
  t += 32;
  draw();
  assert.equal(g.drops('pointerdown', 1, t + 300, false), true);
  assert.equal(g.drops('pointerdown', 1, t + A.SETTLE_MS, false), false);
});

test('on the bar both kinds of changes count together', () => {
  let t = 1000, draws = [];
  const g = A.createGuard({ now: () => t, drawn: (f) => draws.push(f) });
  for (let i = 0; i < 40; i++) { // the bar alone, for longer than taps may be dropped
    g.moved('bar'); t += 32; for (const f of draws.splice(0)) f(); t += 68;
  }
  g.moved('all');
  assert.equal(g.drops('pointerdown', 1, t, true), false, 'on the bar');
  assert.equal(g.drops('pointerdown', 1, t, false), true, 'elsewhere');
});

test('a page that moves again and again can still be used', () => {
  // wait: how long the page takes to draw; barFrom: when the bar begins to move by itself as well, over and over
  for (const [wait, barFrom] of [[32, Infinity], [200, Infinity], [32, 1500], [32, 3000], [200, 3000]]) {
    for (const every of [4, 16, 100, 300, 400, 420, 432, 440, 448, 480, 500, 560, 600, 700, 800, 1000]) {
      for (const inBar of [true, false]) {
        let t = 1000, free = 0, longest = 0, run = 0;
        const draws = []; // each one is called, also when a later one waits
        const g = A.createGuard({ now: () => t, drawn: (f) => { draws.push([t + wait, f]); } });
        for (let i = 0; i < 24000; i += 4, t += 4) {
          if (i % every === 0) { g.moved('all'); if (i >= barFrom) g.moved('bar'); }
          while (draws.length && t >= draws[0][0]) draws.shift()[1]();
          if (g.drops('pointerdown', 1, t, inBar)) { run += 4; longest = Math.max(longest, run); } else { run = 0; free += 4; }
        }
        const what = `every ${every} ms, drawn after ${wait}, the bar from ${barFrom}, in it ${inBar}`;
        assert.ok(longest <= A.MOST_MS + wait + 50, `${what}: dropped for ${longest} ms`);
        assert.ok(free >= 24000 * 0.45, `${what}: usable for ${free} ms of 24000`);
      }
    }
  }
});

test('switched off, nothing happens, and switching off leaves no timer behind', () => {
  const r = rig(false);
  r.tapField(); r.a.key(); r.a.field(false); r.wait(5000);
  assert.deepEqual(r.did, []);
  r.a.enable(true);
  r.tapField(); r.a.field(false); r.a.enable(false); r.wait(5000);
  assert.deepEqual(r.did, ['show']);
});
