// Unit tests for web/practice.js: the exercises, done with what the page would send to a host.
// Run: node --test web/test/*.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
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

// A page in which practice.js and app.js run as scripts. has: what the canvas can draw, broken: practice.js did not load
// session: what the gateway answers for /api/session
function page({ roundRect = true, broken = false, session } = {}) {
  const used = [];
  const any = new Proxy({}, { get: (_, k) => (k === 'measureText' ? () => ({ width: 1 }) : k === 'roundRect' && !roundRect ? undefined : () => {}), set: () => true });
  const boxes = [], forget = { disabled: false };
  class Real { constructor() { used.push('connected'); } }
  class Storage { setItem(k) { used.push('set ' + k); } removeItem(k) { used.push('remove ' + k); } }
  const w = {
    WebSocket: Real, RTCPeerConnection: Real, Storage, EventTarget, Event, URL, performance, setTimeout, clearTimeout,
    console: { error: (m) => used.push(m) },
    Response,
    fetch: async (u) => { used.push('fetch ' + u); return session && new Response(JSON.stringify(session)); },
    requestAnimationFrame: () => {},
    matchMedia: () => ({ matches: true }),
    location: { protocol: 'https:', assign() {} },
    document: {
      createElement: () => ({ getContext: () => any, setAttribute() {} }),
      querySelector: (s) => (s === 'script[src$="/practice.js"]' ? {} : null),
      getElementById: (id) => (id === 'sug-forget' ? forget : null),
      body: { appendChild: (b) => boxes.push(b.textContent) },
    },
    Y2I18n: { t: (k) => k, msg: (key, vars) => ({ key, vars }), text: (m) => m.key },
    Y2KeyChars: { SYMBOLS: {} }, Y2KeyInput: { hostLayout: () => 'us' },
  };
  for (const k of ['Y2Session', 'Y2SoftKeys', 'Y2Layout', 'Y2Clipboard', 'Y2Touch', 'Y2Cursor', 'Y2Sdp', 'Y2Shortcuts', 'Y2AutoKbd', 'Y2TouchBar']) w[k] = {};
  w.window = w;
  vm.createContext(w);
  const run = (f) => vm.runInContext(fs.readFileSync(path.join(__dirname, '..', f), 'utf8'), w);
  if (!broken) run('practice.js');
  return { w, used, boxes, run, Real, forget };
}

test('practice takes the place of the connection, also where the canvas cannot draw round corners', () => {
  for (const roundRect of [true, false]) {
    const { w, used, Real, forget } = page({ roundRect });
    assert.ok(w.Y2Practice, String(roundRect));
    assert.notEqual(w.WebSocket, Real);
    assert.notEqual(w.RTCPeerConnection, Real);
    const s = new w.Storage();
    for (const k of ['y2-remote.ja-words', 'other']) { s.setItem(k, ''); s.removeItem(k); }
    assert.deepEqual(used, ['set other', 'remove other'], 'the words that were learned stay as they are');
    assert.ok(forget.disabled, 'and the button does not say that they are forgotten');
  }
});

test('nothing that needs the computer is offered: no terminal, no sound', async () => {
  const { w } = page({ session: { authenticated: true, conv: true, shell: true, sound: true, two_networks: true, settings_trial: {}, settings_edited: true } });
  assert.equal(await (await w.fetch('/api/session')).text(), '{"authenticated":true,"conv":true}');
});

test('without practice.js the practice page does not connect to the computer', () => {
  const { used, boxes, run } = page({ broken: true });
  run('app.js');
  assert.deepEqual(boxes, ['Practice could not start. Nothing was connected. Load the page again.']);
  assert.ok(!used.includes('connected') && !used.some((u) => u.startsWith('fetch')), used.join('; '));
});

test('the page connects only in the places that practice takes', () => {
  const dir = path.join(__dirname, '..');
  const at = (re) => fs.readdirSync(dir).filter((f) => f.endsWith('.js') && f !== 'practice.js')
    .flatMap((f) => (fs.readFileSync(path.join(dir, f), 'utf8').match(re) || []).map(() => f));
  assert.deepEqual(at(/new (?:window\.)?WebSocket\b/g), ['app.js']);
  assert.deepEqual(at(/new (?:window\.)?RTCPeerConnection\b/g), ['app.js']);
  assert.deepEqual(at(/\b(?:sendBeacon|EventSource|XMLHttpRequest|WebTransport)\b/g), []);
});

test('the words learned by the page have the names that practice leaves alone', () => {
  const src = (f) => fs.readFileSync(path.join(__dirname, '..', f), 'utf8');
  const names = [...src('app.js').matchAll(/(?:SUG_WORDS_KEY|JA_PAIRS_KEY) = '([^']+)'/g)].map((m) => m[1]);
  assert.equal(names.length, 2);
  for (const n of names) assert.ok(src('practice.js').includes(`'${n}'`), n);
});
