// Unit tests for the rules of the touch bar (web/touchbar.js).
// Run: node --test web/test/touchbar.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const TB = require('../touchbar.js');

const flow = () => { const c = { t: 1000 }; const f = TB.createFlow({ now: () => c.t }); return { c, f }; };
const at = (f) => { const s = f.state(); return s.kind + (s.dead ? ' dead' : ''); };

test('password fields, the lock screen and an unknown screen: nothing to press, whatever else is on', () => {
  for (const scene of ['password', 'locked', 'unknown', undefined]) {
    for (const words of [false, true]) {
      assert.equal(TB.kindOf({ scene, fn: false, words, click: true }), 'rest');
      assert.equal(TB.kindOf({ scene: 'normal', fn: false, words, click: true }), 'click');
      assert.equal(TB.kindOf({ scene, fn: false, words }), 'rest');
      assert.equal(TB.kindOf({ scene, fn: true, words }), 'fn'); // F1 to F12 tell and change nothing by themselves
    }
  }
  assert.equal(TB.kindOf({ scene: 'normal', fn: true, words: true }), 'fn');
  assert.equal(TB.kindOf({ scene: 'normal', fn: false, words: true }), 'words');
  assert.equal(TB.kindOf({ scene: 'normal', fn: false, words: false }), 'idle');
});

test('no trackpad below the keys: wherever a slide on them does nothing, the bar is one, also when it is switched off', () => {
  const kind = (s) => TB.kindOf({ scene: 'normal', fn: false, click: false, words: false, pad: true, field: false, off: false, ...s });
  for (const off of [false, true]) {
    for (const scene of ['password', 'locked', 'unknown', undefined]) for (const words of [false, true]) assert.equal(kind({ scene, words, off }), 'pad');
    assert.equal(kind({ field: true, off }), 'pad');
    assert.equal(kind({ field: true, words: true, off }), off ? 'off' : 'words'); // (a reading goes on; Space held is the way then)
    // the buttons after a slide, and while Space is held (also over the words, and on a screen of which nothing is known)
    for (const scene of ['normal', 'password', undefined]) assert.equal(kind({ scene, click: true, words: true, field: true, off }), 'click');
    assert.equal(kind({ words: true, off }), off ? 'off' : 'words');
  }
  assert.equal(kind({}), 'idle');
  assert.equal(kind({ off: true }), 'off'); // the strip as it is without the bar
  assert.equal(kind({ fn: true, scene: 'password' }), 'fn'); // while the person has the F keys there
  assert.equal(kind({ fn: true, click: true }), 'click'); // (the way back to typing is there on the Fn page as well)
  assert.equal(kind({ fn: true, click: true, fkey: true }), 'fn'); // (an F key that is down stays under its finger)
  // with a trackpad below the keys nothing of this is there
  for (const field of [false, true]) assert.equal(kind({ pad: false, field }), 'idle');
  assert.equal(kind({ pad: false, scene: 'password', field: true }), 'rest');
});

test('after the words: empty for a moment, then the items, which take no finger at first', () => {
  for (const [lang, blank] of [['ja', TB.BLANK_JA_MS], ['en', TB.BLANK_EN_MS]]) {
    const { c, f } = flow();
    f.set('idle');
    assert.equal(at(f), 'idle'); // (opened by the person: nothing was there to aim at)
    f.set('words', lang);
    c.t += TB.DEAD_MS;
    assert.equal(at(f), 'words');
    f.set('idle');
    assert.equal(at(f), 'blank dead');
    assert.equal(f.state().next, blank);
    c.t += blank;
    assert.equal(at(f), 'idle dead');
    assert.equal(f.state().next, TB.DEAD_MS);
    c.t += TB.DEAD_MS;
    assert.equal(at(f), 'idle');
    assert.equal(f.state().next, 0);
  }
});

test('a busy page: no finger that came down before the new items could be seen, and for the time after it, is taken', () => {
  const c = { t: 1000 }, frames = [];
  let told = 0;
  const f = TB.createFlow({ now: () => c.t, drawn: (fn) => frames.push(fn), changed: () => { told++; } });
  f.set('idle');
  f.set('pad'); // the host went to a password field at 1000, and the page is busy until 1900
  c.t = 1900;
  assert.deepEqual(f.state(1100), { kind: 'pad', dead: true, next: 0 });
  assert.equal(f.state(1890).dead, true);
  frames.shift()();
  assert.equal(told, 1);
  c.t = 1900 + TB.DEAD_MS + 500; // busy again
  assert.equal(f.state(1900 + TB.DEAD_MS - 1).dead, true);
  assert.equal(f.state(1900 + TB.DEAD_MS).dead, false);
  // other items before the last ones were drawn: these do not open the bar
  f.set('click');
  f.touch();
  frames.shift()();
  assert.equal(f.state(c.t + 9999).dead, true);
  frames.shift()();
  c.t += TB.DEAD_MS;
  assert.equal(f.state(c.t).dead, false);
  // after words: the finger is not taken before the items are there, however late they come
  f.set('words', 'ja');
  frames.shift()();
  f.set('idle');
  c.t += TB.BLANK_JA_MS + 2000;
  assert.equal(f.state(c.t).dead, true);
  assert.equal(f.state().kind, 'idle'); // now they are drawn
  assert.equal(f.state(c.t).dead, true);
  frames.shift()();
  c.t += TB.DEAD_MS;
  assert.equal(f.state(c.t).dead, false);
  assert.equal(frames.length, 0);
});

test('switched on again: the items are there at once, not after the moment that follows words', () => {
  const { c, f } = flow();
  f.set('off'); c.t += 5000;
  f.set('idle');
  assert.equal(at(f), 'idle dead');
  c.t += TB.DEAD_MS;
  assert.equal(at(f), 'idle');
});

test('the words come back within that moment: at once, and they take the finger', () => {
  const { c, f } = flow();
  f.set('idle'); f.set('words', 'en'); c.t += 1000;
  f.set('idle'); c.t += 300;
  f.set('words', 'en');
  assert.equal(at(f), 'words');
});

test('every other change under the finger is dead for a moment; the same kind again is not a change', () => {
  const { c, f } = flow();
  f.set('idle');
  for (const k of ['words', 'fn', 'idle', 'rest', 'idle']) {
    c.t += 5000;
    f.set(k);
    assert.equal(at(f), k + ' dead');
    c.t += TB.DEAD_MS - 1;
    f.set(k);
    assert.equal(at(f), k + ' dead');
    c.t += 1;
    assert.equal(at(f), k);
  }
  f.touch();
  assert.equal(at(f), 'idle dead');
});

test('a password field right after the words: not the items for even a moment', () => {
  const { c, f } = flow();
  f.set('idle'); f.set('words', 'ja'); c.t += 1000;
  f.set('idle'); c.t += 100;
  f.set('rest');
  assert.equal(at(f), 'rest dead');
  c.t += 5000;
  assert.equal(at(f), 'rest');
});

test('the chosen items: broken or unknown values, adding, taking out, moving', () => {
  for (const v of [null, 1, 'copy', {}, ['copy', 3]]) assert.deepEqual(TB.clean(v), TB.DEFAULT);
  assert.deepEqual(TB.clean(['mute', 'x', '__proto__', 'mute', 'copy']), ['mute', 'copy']);
  assert.deepEqual(TB.clean([]), []); // none is a choice
  assert.deepEqual(TB.clean(['x', 'y']), TB.DEFAULT, 'nothing of it is known: from another version');
  assert.deepEqual(TB.toggle(['copy', 'paste', 'play'], 'cut'), ['copy', 'paste', 'cut', 'play']);
  assert.deepEqual(TB.toggle(['copy'], 'mute'), ['copy', 'mute']);
  assert.deepEqual(TB.toggle(['copy', 'mute'], 'copy'), ['mute']);
  assert.deepEqual(TB.toggle(['copy'], 'x'), ['copy']);
  assert.deepEqual(TB.move(['copy', 'cut', 'play'], 'play'), ['copy', 'play', 'cut']);
  assert.deepEqual(TB.move(['copy', 'cut'], 'copy'), ['copy', 'cut']);
});

test('the items shown: no app switching where the host does not allow it; after a selection copy, paste and cut first', () => {
  const ids = (s) => TB.idleItems({ chosen: TB.DEFAULT, apps: true, ...s }).map((i) => i.id);
  assert.deepEqual(ids({}), TB.DEFAULT);
  assert.deepEqual(ids({ apps: false }), TB.DEFAULT.filter((i) => i !== 'switch' && i !== 'overview'));
  assert.deepEqual(ids({ selected: true }).slice(0, 4), ['copy', 'paste', 'cut', 'switch']);
  assert.deepEqual(ids({ os: 'macos' }), TB.DEFAULT.filter((i) => i !== 'play'), 'the helper cannot press it there');
  assert.deepEqual(ids({ os: 'linux' }), TB.DEFAULT);
  assert.equal(new Set(ids({ selected: true })).size, ids({ selected: true }).length);
  assert.deepEqual(ids({ chosen: ['play'], own: [{}, {}] }), ['play', 'own-0', 'own-1']);
});

test('every item sends keys that exist, and has a name', () => {
  for (const i of TB.ITEMS) {
    assert.ok(i.name.key);
    for (const os of ['linux', 'windows', 'macos']) for (const c of i.slide || i.keys[os]) assert.match(c, /^[A-Z][A-Za-z0-9]{0,31}$/);
  }
  assert.ok(TB.DEFAULT.every((d) => TB.IDS.includes(d)));
  // nothing that ends or stops the program in a terminal window is there without being chosen
  for (const os of ['linux', 'windows']) {
    for (const d of TB.DEFAULT) assert.ok(!['ControlLeft+KeyC', 'ControlLeft+KeyZ'].includes((TB.byId(d).keys || { [os]: [] })[os].join('+')), d);
  }
  assert.notEqual(TB.byId('copy').keys.linux.join('+'), 'ControlLeft+KeyC');
});

test('sliding on the volume: one step for each STEP_PX, back again too', () => {
  const s = TB.createSlide(100);
  assert.equal(s.move(100 + TB.STEP_PX - 1), 0);
  assert.equal(s.moved(), false);
  assert.equal(s.move(100 + TB.STEP_PX * 3), 3);
  assert.equal(s.move(100 + TB.STEP_PX * 3 + 2), 0);
  assert.equal(s.move(100 - TB.STEP_PX), -4);
  assert.equal(s.moved(), true);
  assert.equal(s.move(100), 1);
  assert.equal(s.moved(), true, 'back where it began: still not a tap');
});

test('what probably selects something: Shift and the arrows, and select all', () => {
  assert.equal(TB.selects('ArrowLeft', ['shift'], 'linux'), true);
  assert.equal(TB.selects('End', ['shift', 'ctrl'], 'linux'), true);
  assert.equal(TB.selects('ArrowLeft', [], 'linux'), false);
  assert.equal(TB.selects('KeyA', ['ctrl'], 'windows'), true);
  assert.equal(TB.selects('KeyA', ['ctrl'], 'macos'), false);
  assert.equal(TB.selects('KeyA', ['meta'], 'macos'), true);
  assert.equal(TB.selects('KeyA', ['shift'], 'linux'), false);
});
