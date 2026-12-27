// Unit tests for web/practice.js: the exercises, done with what the page would send to a host.
// Run: node --test web/test/*.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { W, H, STEPS, charOf, createWorld } = require('../practice.js');

function world(layout = 'us') {
  const w = { clock: 0, left: 0, refused: 0 };
  Object.assign(w, createWorld({ touch: true, layout: () => layout, now: () => w.clock, leave: () => w.left++, refused: () => w.refused++ }));
  w.press = (x, y, b = 1) => w.input({ t: 'button', x: x / W, y: y / H, b });
  w.click = (x, y, b) => { w.press(x, y, b); w.press(x, y, 0); w.clock += 100; };
  w.skipTo = (id) => { while (w.step() !== id) w.click(1060, 56); w.clock += 5000; };
  w.key = (code, ...mods) => {
    for (const m of mods) w.input({ t: 'key', code: m, down: true });
    w.input({ t: 'key', code, down: true });
    w.input({ t: 'key', code, down: false });
    for (const m of mods) w.input({ t: 'key', code: m, down: false });
  };
  return w;
}

test('every exercise, done as asked, leads to the next', () => {
  const w = world();
  const done = [];
  const did = (id) => { assert.notEqual(w.step(), id, id); done.push(id); w.clock += 5000; };
  w.click(640, 390);
  did('click');
  w.click(640, 390);
  w.click(642, 391);
  did('double');
  w.click(640, 390, 2);
  w.click(660, 410);
  did('right');
  w.press(260, 400);
  w.motion({ x: 700 / W, y: 380 / H });
  w.motion({ x: 990 / W, y: 400 / H });
  w.press(990, 400, 0);
  did('drag');
  for (let i = 0; i < 40 && w.step() === 'scroll'; i++) w.input({ t: 'wheel', x: 0.5, y: 0.5, dx: 0, dy: 120 });
  did('scroll');
  w.click(520 + 17, 400 + 17);
  did('zoom');
  w.click(640, 390);
  w.input({ t: 'text', text: 'hi' });
  w.key('Enter');
  did('type');
  assert.deepEqual(done, STEPS.map((s) => s.id));
  assert.equal(w.step(), 'end');
  w.click(400, 430);
  assert.equal(w.step(), 'click', 'again');
  w.skipTo('end');
  w.click(840, 430);
  assert.equal(w.left, 1, 'to the computer');
});

test('something else does not count', () => {
  const w = world();
  w.click(100, 600);
  w.click(640, 390, 2);
  assert.equal(w.step(), 'click');
  w.skipTo('double');
  w.click(640, 390);
  w.clock += 1000;
  w.click(640, 390);
  assert.equal(w.step(), 'double', 'two slow taps');
  w.skipTo('right');
  w.click(640, 390);
  w.click(640, 390, 2);
  w.click(100, 600);
  assert.equal(w.state.menu, null, 'a click elsewhere closes the menu');
  assert.equal(w.step(), 'right');
  w.skipTo('drag');
  w.press(260, 400);
  w.motion({ x: 600 / W, y: 400 / H });
  w.press(600, 400, 0);
  assert.equal(w.step(), 'drag');
  w.press(600, 400);
  w.motion({ x: 600 / W, y: 0 });
  w.input({ t: 'release_all' });
  assert.deepEqual(w.state.box, { x: 180, y: 320 }, 'under the header it could not be taken again');
  w.skipTo('zoom');
  w.click(520 + 17, 330 + 17);
  assert.equal(w.step(), 'zoom');
  assert.equal(w.state.wrong, true);
});

test('text needs the field, as on a host', () => {
  const w = world();
  w.skipTo('type');
  w.input({ t: 'text', text: 'lost' });
  assert.equal(w.refused, 1);
  w.click(640, 390);
  w.key('Enter');
  assert.equal(w.step(), 'type', 'an empty field is not enough');
  w.key('KeyA', 'ShiftLeft');
  w.key('KeyB');
  w.key('KeyC', 'ControlLeft');
  w.key('Digit2', 'ShiftLeft');
  w.input({ t: 'text', text: '\u{1f600}' });
  assert.equal(w.state.text, 'Ab@\u{1f600}');
  w.key('Backspace');
  w.key('Backspace');
  assert.equal(w.state.text, 'Ab');
});

test('a held modifier ends with release_all', () => {
  const w = world();
  w.skipTo('type');
  w.click(640, 390);
  w.input({ t: 'key', code: 'ControlLeft', down: true });
  w.input({ t: 'release_all' });
  w.key('KeyX');
  assert.equal(w.state.text, 'x');
});

test('the keys follow the layout of the host', () => {
  assert.equal(charOf('Digit2', true, 'jp'), '"');
  assert.equal(charOf('Digit2', true, 'us'), '@');
  assert.equal(charOf('Digit0', false, 'jp'), '0');
  assert.equal(charOf('Numpad7', false, 'us'), '7');
  assert.equal(charOf('F1', false, 'us'), '');
});

test('nonsense in a position is ignored', () => {
  const w = world();
  w.motion({ x: NaN, y: 0.5 });
  w.input({ t: 'button', b: 0 });
  assert.deepEqual([w.state.x, w.state.y], [W / 2, H / 2]);
});

test('the words learned by the page have the names that practice leaves alone', () => {
  const src = (f) => fs.readFileSync(path.join(__dirname, '..', f), 'utf8');
  const names = [...src('app.js').matchAll(/(?:SUG_WORDS_KEY|JA_PAIRS_KEY) = '([^']+)'/g)].map((m) => m[1]);
  assert.equal(names.length, 2);
  for (const n of names) assert.ok(src('practice.js').includes(`'${n}'`), n);
});
