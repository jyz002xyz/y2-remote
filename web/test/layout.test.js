// Unit tests for web/layout.js (the layout while a software keyboard is open, F1). Run: node --test web/test/layout.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const L = require('../layout.js');

const vv = (height, extra) => ({ offsetLeft: 0, offsetTop: 0, width: 390, height, ...extra });

test('keyboard detection needs active input and a visible area clearly shorter than the window', () => {
  assert.equal(L.keyboardOpen(true, 844, vv(500)), true);
  assert.equal(L.keyboardOpen(false, 844, vv(500)), false); // the key-input field and the like: not our input
  assert.equal(L.keyboardOpen(true, 844, vv(844)), false);
  assert.equal(L.keyboardOpen(true, 844, vv(844 - L.KEYBOARD_MIN_PX + 1)), false); // browser bars
  assert.equal(L.keyboardOpen(true, 844, vv(844 - L.KEYBOARD_MIN_PX)), true);
  assert.equal(L.keyboardOpen(true, 844, null), false); // no visualViewport
  assert.equal(L.keyboardOpen(true, 0, vv(0)), false);
});

test('the strip is high only for the touch bar and where there is room; with it five rows of keys fill the keyboard', () => {
  const split = (h) => ({ top: { top: 0, height: 300 }, bottom: { top: 300, height: h }, source: 'manual' });
  assert.equal(L.stripHeight(true, split(344), 44), L.BAR_H);
  assert.equal(L.stripHeight(true, split(343), 44), L.STRIP_H);
  assert.equal(L.stripHeight(false, split(600), 44), L.STRIP_H);
  const six = L.notebookLayout(split(400), 816, 44, 42, false, null, 0, false);
  const five = L.notebookLayout(split(400), 816, 44, 42, false, null, 0, true);
  assert.equal(six.keyboard.height, six.keyboard.rowH * 6);
  assert.equal(five.keyboard.height, five.keyboard.rowH * 5);
  assert.ok(five.keyboard.rowH > six.keyboard.rowH, 'the row that is gone makes the others higher');
  assert.equal(five.pad.top + five.pad.height, 700, 'down to the bottom');
});

test('a pinch zoom of the page is not taken for a keyboard', () => {
  assert.equal(L.keyboardOpen(true, 844, vv(844 / 2, { scale: 2 })), false);
  assert.equal(L.keyboardOpen(true, 844, vv(500 / 2, { scale: 2 })), true); // zoomed and a keyboard
});

test('the button that undoes a zoom of the page is in the visible part, at its usual size', () => {
  assert.equal(L.pageFitPlace(null, 390, true), null);
  assert.equal(L.pageFitPlace(vv(844), 390, true), null);
  assert.equal(L.pageFitPlace(vv(844), 400, true), null); // not for a hair
  assert.notEqual(L.pageFitPlace(vv(844), 400, false), null); // but it stays until the page is back
  assert.equal(L.pageFitPlace(vv(844), 390, false), null);
  assert.equal(L.pageFitPlace(vv(844, { scale: 1.5 }), 390, true), null); // a text size chosen in the browser: all of the page is visible
  const p = L.pageFitPlace({ offsetLeft: 100, offsetTop: 200, width: 195, height: 422 }, 390, true);
  assert.equal(p.scale, 0.5);
  assert.equal(p.left, 100 + (195 - L.PAGE_FIT_W / 2) / 2);
  assert.ok(p.top > 200 && p.top < 260);
});

test('iPhone portrait: row above the keyboard, bar above the row, video in the rest', () => {
  const r = L.keyboardLayout(vv(480), 44, 40);
  assert.deepEqual(r.row, { left: 0, top: 436, width: 390, height: 44 });
  assert.deepEqual(r.bar, { left: 0, top: 396, width: 390, height: 40 });
  assert.deepEqual(r.stage, { left: 0, top: 0, width: 390, height: 396 });
});

test('a scrolled visual viewport moves everything with it', () => {
  const r = L.keyboardLayout(vv(480, { offsetTop: 120, offsetLeft: 3.4 }), 44, 40);
  assert.equal(r.stage.top, 120);
  assert.equal(r.stage.left, 3);
  assert.equal(r.row.top, 120 + 480 - 44);
  assert.equal(r.bar.top + r.bar.height, r.row.top);
  assert.equal(r.stage.top + r.stage.height, r.bar.top);
});

test('no row: the bar sits right above the keyboard', () => {
  const r = L.keyboardLayout(vv(480), 0, 40);
  assert.equal(r.row.height, 0);
  assert.equal(r.bar.top, 440);
  assert.equal(r.stage.height, 440);
});

test('a very small visible area (phone held sideways) keeps a quarter for the video', () => {
  const r = L.keyboardLayout(vv(160, { width: 844 }), 44, 120);
  assert.equal(r.stage.height, 40);
  assert.equal(r.row.height, 44);
  assert.equal(r.bar.height, 160 - 44 - 40);
  const tiny = L.keyboardLayout(vv(40), 44, 40);
  assert.equal(tiny.stage.height, 10);
  assert.equal(tiny.row.height, 30);
  assert.equal(tiny.bar.height, 0);
  for (const p of [r, tiny]) {
    assert.equal(p.stage.top + p.stage.height, p.bar.top);
    assert.equal(p.bar.top + p.bar.height, p.row.top);
  }
});
