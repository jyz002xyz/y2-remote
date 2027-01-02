// Unit tests for web/fit.js (the computer's screen in the shape of this device's).
// Run: node --test web/test/*.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const F = require('../fit.js');

test('every size can be asked for and has the shape of the device', () => {
  for (const mode of ['large', 'normal', 'small']) {
    for (let w = 200; w <= 6000; w += 97) {
      for (let h = 200; h <= 6000; h += 89) {
        const s = F.sizeFor(w, h, mode);
        const at = `${mode} ${w}x${h}`;
        if (s === null) {
          assert.ok(h / w > 10, at); // only a strip
          continue;
        }
        assert.ok(s.w >= 320 && s.h >= 320 && s.w <= 3840 && s.h <= 3840 && s.w * s.h <= 3840 * 2160, `${at}: ${s.w}x${s.h}`);
        assert.equal(s.w % 32, 0, at);
        assert.equal(s.h % 2, 0, at);
        if (s.h > 320 && s.w > 320) assert.ok(Math.abs(s.w / s.h / (w / h) - 1) < 0.01, `${at}: ${s.w}x${s.h}`);
      }
    }
  }
});

test('text size: a phone, a tablet, a computer', () => {
  assert.deepEqual(F.sizeFor(434, 669, 'normal'), { w: 640, h: 986 });
  assert.deepEqual(F.sizeFor(844, 390, 'normal'), { w: 1248, h: 576 });
  assert.deepEqual(F.sizeFor(820, 1180, 'normal'), { w: 1024, h: 1472 });
  assert.deepEqual(F.sizeFor(1920, 1080, 'normal'), { w: 1920, h: 1080 });
  assert.ok(F.sizeFor(434, 669, 'large').w < 640);
  assert.ok(F.sizeFor(434, 669, 'small').w > 640);
  for (const bad of [[0, 0, 'normal'], [NaN, 5, 'normal'], [434, 669, 'off'], [434, 669, undefined]]) assert.equal(F.sizeFor(...bad), null);
});

test('what counts as another size', () => {
  const p = { w: 434, h: 669 };
  assert.ok(F.differs(p, { w: 840, h: 390 }, false)); // turned
  assert.ok(F.differs(p, { w: 840, h: 390 }, true));
  assert.ok(!F.differs(p, { w: 434, h: 740 }, false)); // the browser's bar went away
  assert.ok(F.differs(p, { w: 434, h: 380 }, false));
  assert.ok(!F.differs(p, { w: 434, h: 380 }, true)); // a keyboard
  assert.ok(F.differs(null, p, false) && F.differs(p, null, false) && !F.differs(null, null, false));
});

// page is a page with the setting. saved: the stored choice; open: the control channel is open
function page(saved) {
  const p = { sent: [], open: true, size: { w: 434, h: 669 }, typing: false, store: saved ? { 'y2-remote.fit': saved } : {} };
  globalThis.localStorage = { getItem: (k) => p.store[k] ?? null, setItem: (k, v) => { p.store[k] = v; } };
  let change;
  p.select = { value: '', blur() {}, addEventListener: (_, f) => { change = f; } };
  p.row = { hidden: true };
  p.choose = (v) => { p.select.value = v; change(); };
  p.fit = F.create({
    select: p.select, row: p.row, area: () => p.size, typing: () => p.typing, held: () => p.zoomed, log() {},
    send(w, h) { if (p.open) p.sent.push(`${w}x${h}`); return p.open; },
  });
  return p;
}

test('off until switched on: nothing is asked for', () => {
  for (const saved of [undefined, 'off', 'bogus']) {
    const p = page(saved);
    assert.equal(p.select.value, 'off');
    assert.equal(p.fit.query(), '');
    p.fit.available(true);
    assert.equal(p.row.hidden, false);
    assert.deepEqual(p.sent, []);
  }
});

test('switched on, turned, and off again', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const p = page();
  p.fit.query();
  p.fit.available(true);
  p.choose('normal');
  assert.deepEqual(p.sent, ['640x986']);
  assert.equal(p.store['y2-remote.fit'], 'normal');
  p.size = { w: 600, h: 500 };
  p.fit.changed();
  t.mock.timers.tick(200);
  p.size = { w: 700, h: 450 };
  p.fit.changed();
  t.mock.timers.tick(200);
  assert.deepEqual(p.sent, ['640x986']); // still turning
  p.size = { w: 844, h: 390 };
  p.fit.changed();
  t.mock.timers.tick(400);
  p.fit.changed();
  t.mock.timers.tick(400);
  assert.deepEqual(p.sent, ['640x986', '1248x576']);
  p.choose('large'); // the same area, another text size
  p.choose('off');
  p.size = { w: 434, h: 669 };
  p.fit.changed();
  t.mock.timers.tick(400);
  assert.deepEqual(p.sent, ['640x986', '1248x576', '992x458', '0x0']);
});

test('the next connection asks from the start, and again only if the device was turned meanwhile', () => {
  const p = page('normal');
  assert.equal(p.fit.query(), 'screen=640x986');
  p.fit.available(true);
  p.fit.available(true);
  assert.deepEqual(p.sent, []);
  p.fit.query();
  p.size = { w: 844, h: 390 };
  p.fit.available(true);
  assert.deepEqual(p.sent, ['1248x576']);
});

test('a zoomed page does not change the size, but the choice does', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const p = page('normal');
  p.fit.query();
  p.fit.available(true);
  p.zoomed = true;
  p.size = { w: 217, h: 335 };
  p.fit.changed();
  t.mock.timers.tick(400);
  assert.deepEqual(p.sent, []);
  p.zoomed = false;
  p.size = { w: 844, h: 390 }; // turned meanwhile
  p.fit.changed();
  t.mock.timers.tick(400);
  assert.deepEqual(p.sent, ['1248x576']);
  p.zoomed = true;
  p.choose('off');
  assert.deepEqual(p.sent, ['1248x576', '0x0']);
  p.size = { w: 422, h: 195 };
  p.choose('normal'); // what the zoomed page measures is not the device: asked for when it is not zoomed any more
  p.fit.changed();
  t.mock.timers.tick(400);
  assert.deepEqual(p.sent, ['1248x576', '0x0']);
  p.zoomed = false;
  p.size = { w: 844, h: 390 };
  p.fit.changed();
  t.mock.timers.tick(400);
  assert.deepEqual(p.sent, ['1248x576', '0x0', '1248x576']);
  p.zoomed = true;
  p.choose('large'); // the same area, another text size
  p.zoomed = false;
  for (let i = 0; i < 2; i++) {
    p.fit.changed();
    t.mock.timers.tick(400);
  }
  assert.deepEqual(p.sent, ['1248x576', '0x0', '1248x576', '992x458']);
});

test('a connection from a zoomed page asks for the size of the device, not of the page', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const p = page('normal');
  p.fit.query();
  p.fit.available(true);
  p.zoomed = true;
  p.size = { w: 217, h: 335 };
  assert.equal(p.fit.query(), 'screen=640x986');
  p.fit.available(true);
  p.zoomed = false;
  p.size = { w: 434, h: 669 };
  p.fit.changed();
  t.mock.timers.tick(400);
  assert.deepEqual(p.sent, []);

  const q = page('normal'); // zoomed from the start
  q.zoomed = true;
  q.size = { w: 217, h: 335 };
  assert.equal(q.fit.query(), '');
  q.fit.available(true);
  assert.deepEqual(q.sent, []);
  q.zoomed = false;
  q.size = { w: 434, h: 669 };
  q.fit.changed();
  t.mock.timers.tick(400);
  assert.deepEqual(q.sent, ['640x986']);
});

test('a size chosen while connecting, or while nothing can be sent, is asked for afterwards, and once', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const p = page('normal');
  p.fit.query();
  p.fit.available(true);
  p.fit.query(); // connecting again
  p.choose('large');
  assert.deepEqual(p.sent, []);
  p.fit.available(true);
  assert.equal(p.sent.length, 1);
  p.fit.changed();
  t.mock.timers.tick(400);
  assert.equal(p.sent.length, 1);

  p.open = false;
  p.choose('small');
  p.open = true;
  p.fit.changed(); // the same area
  t.mock.timers.tick(400);
  assert.equal(p.sent.length, 2);

  p.open = false;
  p.choose('large');
  p.open = true;
  p.fit.query(); // the new connection has the size from the start
  p.fit.available(true);
  assert.equal(p.sent.length, 2);
});

test('a computer that cannot do it is not asked, and what could not be sent is sent later', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const p = page('normal');
  p.fit.query();
  p.fit.available(false);
  assert.equal(p.row.hidden, true);
  p.size = { w: 844, h: 390 };
  p.fit.changed();
  t.mock.timers.tick(400);
  assert.deepEqual(p.sent, []);
  p.open = false;
  p.fit.available(true);
  p.open = true;
  p.fit.changed();
  t.mock.timers.tick(400);
  assert.deepEqual(p.sent, ['1248x576']);
});
