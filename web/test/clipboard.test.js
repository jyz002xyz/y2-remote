// Unit tests for web/clipboard.js (clipboard sharing: message validation, chunks, policy, reassembly, the controller).
// Run: node --test web/test/clipboard.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const C = require('../clipboard.js');
const I = require('../i18n.js');

const POLICY = {
  to_host: ['text', 'image', 'file'], to_client: ['text', 'image', 'file'],
  max_text: 1 << 20, max_image: 32 << 20, max_file: 256 << 20, max_files: 20, max_total: 1 << 30, rate: 8 << 20,
};
const PNG = Uint8Array.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 13]);
const J = (o) => JSON.stringify(o);
const flush = async (n = 20) => { for (let i = 0; i < n; i++) await new Promise((r) => setImmediate(r)); };

function memStorage(init) {
  const m = new Map(Object.entries(init || {}));
  return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, String(v)), map: m };
}

// A fake environment for the controller: records what is sent and shown, with manual timers
function fakeEnv(opts) {
  opts = opts || {};
  const env = {
    json: [], bin: [], notices: [], logs: [], timers: new Map(), nextTimer: 1, availables: [],
    bufferedValue: 0, lowCalls: 0, storage: opts.storage || memStorage(), clock: 0, slept: 0,
    now() { return env.clock; },
    sleep(ms) { env.slept += ms; env.clock += ms; return Promise.resolve(); },
    sendJSON(o) { env.json.push(JSON.parse(JSON.stringify(o))); return true; },
    sendBinary(b) { env.bin.push(Uint8Array.from(b)); return true; },
    buffered() { return env.bufferedValue; },
    waitLow() { env.lowCalls++; env.bufferedValue = 0; return Promise.resolve(); },
    notify(m, level) { env.notices.push({ m, level, en: I.text(m, true) }); },
    changed() {},
    available(a) { env.availables.push(a); },
    log(l) { env.logs.push(l); },
    setTimer(f, ms) { const h = env.nextTimer++; env.timers.set(h, { f, ms }); return h; },
    clearTimer(h) { env.timers.delete(h); },
    fireTimers() { const t = [...env.timers.values()]; env.timers.clear(); t.forEach((x) => x.f()); },
  };
  return env;
}

function started(opts) {
  const env = fakeEnv(opts);
  const ctrl = C.createController(env);
  ctrl.onOpen();
  ctrl.onMessage(J({ type: 'clip_policy', policy: (opts && opts.policy) || POLICY }));
  return { env, ctrl };
}

const lastJSON = (env) => env.json[env.json.length - 1];

// ---------------- validation ----------------

test('validName follows ipc.ValidClipName', () => {
  assert.ok(C.validName('report.pdf'));
  assert.ok(C.validName('\u65e5\u672c\u8a9e.txt'));
  assert.ok(C.validName('a'.repeat(255)));
  assert.ok(!C.validName('a'.repeat(256)));
  assert.ok(!C.validName('\u3042'.repeat(86))); // 258 bytes
  assert.ok(!C.validName(''));
  assert.ok(!C.validName('a\nb'));
  assert.ok(!C.validName('a\u0085b'));
  assert.ok(!C.validName('a\u007fb'));
  assert.ok(!C.validName('\ud800x'));
  assert.ok(!C.validName(42));
});

test('validPolicy: kinds, limits and no unknown fields', () => {
  assert.ok(C.validPolicy(POLICY));
  assert.ok(C.validPolicy({ ...POLICY, to_host: [], to_client: [] }));
  assert.ok(!C.validPolicy({ ...POLICY, to_host: ['html'] }));
  assert.ok(!C.validPolicy({ ...POLICY, to_host: ['text', 'text'] }));
  assert.ok(!C.validPolicy({ ...POLICY, to_client: undefined }));
  assert.ok(!C.validPolicy({ ...POLICY, rate: 1 }));
  assert.ok(!C.validPolicy({ ...POLICY, max_files: 101 }));
  assert.ok(!C.validPolicy({ ...POLICY, max_text: 1.5 }));
  assert.ok(!C.validPolicy({ ...POLICY, extra: 1 }));
});

test('parseControl accepts the messages of the protocol', () => {
  const ok = [
    { type: 'clip_policy', policy: POLICY },
    { type: 'clip_offer', id: 7, kind: 'text', items: [{ size: 5 }] },
    { type: 'clip_offer', id: 7, kind: 'file', items: [{ size: 0, name: 'empty.txt' }, { size: 3, name: 'a.txt' }] },
    { type: 'clip_available' },
    { type: 'clip_available', secret: true },
    { type: 'clip_available', kind: 'image', items: [{ size: 100 }] },
    { type: 'clip_accept', id: 1 },
    { type: 'clip_end', id: 2147483647 },
    { type: 'clip_done', id: 3 },
    { type: 'clip_done', id: 3, names: ['a (2).txt'] },
    { type: 'clip_reject', id: 3, reason: 'locked' },
    { type: 'clip_abort', id: 3, reason: 'timeout' },
  ];
  for (const m of ok) assert.ok(C.parseControl(J(m)), J(m));
});

test('parseControl rejects invalid messages', () => {
  const bad = [
    'not json', '[]', '{}', J({ type: 'clip_unknown', id: 1 }),
    J({ type: 'clip_accept' }), J({ type: 'clip_accept', id: 0 }), J({ type: 'clip_accept', id: 2147483648 }),
    J({ type: 'clip_accept', id: 1.5 }), J({ type: 'clip_accept', id: '1' }),
    J({ type: 'clip_accept', id: 1, kind: 'text' }), // unrelated field
    J({ type: 'clip_accept', id: 1, extra: true }),  // unknown field
    J({ type: 'clip_offer', id: 1, kind: 'text', items: [] }),
    J({ type: 'clip_offer', id: 1, kind: 'text', items: [{ size: 0 }] }),
    J({ type: 'clip_offer', id: 1, kind: 'text', items: [{ size: 1 }, { size: 1 }] }),
    J({ type: 'clip_offer', id: 1, kind: 'text', items: [{ size: 1, name: 'x' }] }),
    J({ type: 'clip_offer', id: 1, kind: 'file', items: [{ size: 1 }] }),
    J({ type: 'clip_offer', id: 1, kind: 'file', items: [{ size: 1, name: 'a\u0000b' }] }),
    J({ type: 'clip_offer', id: 1, kind: 'file', items: [{ size: -1, name: 'a' }] }),
    J({ type: 'clip_offer', id: 1, kind: 'file', items: [{ size: 1, name: 'a', mode: 7 }] }),
    J({ type: 'clip_offer', id: 1, kind: 'file', items: Array.from({ length: 101 }, (_, i) => ({ size: 1, name: 'f' + i })) }),
    J({ type: 'clip_offer', id: 1, kind: 'html', items: [{ size: 1 }] }),
    J({ type: 'clip_available', items: [{ size: 1 }] }),
    J({ type: 'clip_available', secret: 'yes' }),
    J({ type: 'clip_reject', id: 1, reason: 'nope' }),
    J({ type: 'clip_abort', id: 1, reason: 'busy' }),
    J({ type: 'clip_done', id: 1, names: ['ok', 'bad\n'] }),
    J({ type: 'clip_policy', policy: { ...POLICY, rate: 0 } }),
    'x'.repeat(61 << 10),
  ];
  for (const b of bad) assert.equal(C.parseControl(b), null, b.slice(0, 120));
});

// ---------------- chunks ----------------

test('chunks: the layout of ipc.AppendClipChunk, and parsing', () => {
  const data = Uint8Array.from([1, 2, 3]);
  const c = C.encodeChunk(0x01020304, 0x0056, 0x0308090a0b, data);
  assert.deepEqual([...c.subarray(0, 14)], [1, 2, 3, 4, 0, 0x56, 0, 0, 0, 3, 8, 9, 10, 11]);
  const p = C.parseChunk(c.buffer);
  assert.deepEqual({ id: p.id, item: p.item, offset: p.offset }, { id: 0x01020304, item: 0x56, offset: 0x0308090a0b });
  assert.equal(C.parseChunk(C.encodeChunk(1, 99, 0, data)).item, 99);
  const q = C.parseChunk(C.encodeChunk(5, 2, 2 ** 33, data));
  assert.deepEqual({ id: q.id, item: q.item, offset: q.offset, data: [...q.data] }, { id: 5, item: 2, offset: 2 ** 33, data: [1, 2, 3] });
});

test('parseChunk rejects malformed chunks', () => {
  const d = new Uint8Array(1);
  assert.equal(C.parseChunk(new Uint8Array(14)), null);                        // no data
  assert.equal(C.parseChunk(C.encodeChunk(0, 0, 0, d)), null);                 // id 0
  assert.equal(C.parseChunk(C.encodeChunk(2 ** 31, 0, 0, d)), null);          // id out of range
  assert.equal(C.parseChunk(C.encodeChunk(1, 100, 0, d)), null);               // item index out of range
  assert.equal(C.parseChunk(C.encodeChunk(1, 0, 16 * 2 ** 30 + 1, d)), null);  // offset out of range
  assert.equal(C.parseChunk(C.encodeChunk(1, 0, 0, new Uint8Array(C.CHUNK + 1))), null);
  assert.ok(C.parseChunk(C.encodeChunk(1, 0, 0, new Uint8Array(C.CHUNK))));
});

// ---------------- policy and device restriction ----------------

test('effective: the server policy intersected with the device restriction', () => {
  const server = { ...POLICY, to_host: ['text', 'file'], to_client: ['image'] };
  assert.deepEqual(C.effective(server, { to_host: ['file', 'image'], to_client: ['text', 'image', 'file'] }),
    { to_host: ['file'], to_client: ['image'] });
  assert.deepEqual(C.effective(null, null), { to_host: [], to_client: [] });
});

test('checkItems mirrors ipc.ClipPolicy.CheckItems', () => {
  const p = { ...POLICY, max_text: 10, max_file: 100, max_files: 2, max_total: 150 };
  assert.equal(C.checkItems(p, 'text', [{ size: 10 }]), '');
  assert.equal(C.checkItems(p, 'text', [{ size: 11 }]), 'too_large');
  assert.equal(C.checkItems(p, 'file', [{ size: 100, name: 'a' }, { size: 50, name: 'b' }]), '');
  assert.equal(C.checkItems(p, 'file', [{ size: 100, name: 'a' }, { size: 51, name: 'b' }]), 'too_large');
  assert.equal(C.checkItems(p, 'file', [{ size: 1, name: 'a' }, { size: 1, name: 'b' }, { size: 1, name: 'c' }]), 'too_large');
});

test('the device restriction is saved per device; unreadable values give the default', () => {
  const s = memStorage();
  assert.deepEqual(C.loadDevice(s), { to_host: ['text', 'image', 'file'], to_client: ['text', 'image', 'file'] });
  assert.ok(C.saveDevice(s, { to_host: ['text'], to_client: [] }));
  assert.deepEqual(C.loadDevice(s), { to_host: ['text'], to_client: [] });
  s.setItem(C.DEVICE_KEY, '{"to_host":["html"],"to_client":[]}');
  assert.deepEqual(C.loadDevice(s).to_host, ['text', 'image', 'file']);
  s.setItem(C.DEVICE_KEY, 'garbage');
  assert.deepEqual(C.loadDevice(s).to_client, ['text', 'image', 'file']);
  assert.equal(C.saveDevice({ setItem() { throw new Error('private'); } }, { to_host: [], to_client: [] }), false);
});

// ---------------- reassembly ----------------

const chunk = (id, item, offset, bytes) => ({ id, item, offset, data: Uint8Array.from(bytes) });

test('assembler: items in order, from offset 0 without gaps, zero-size files skipped', () => {
  const a = C.createAssembler({ id: 9, items: [{ size: 3, name: 'a' }, { size: 0, name: 'b' }, { size: 2, name: 'c' }] });
  assert.equal(a.add(chunk(9, 0, 0, [1, 2])), '');
  assert.equal(a.add(chunk(9, 0, 2, [3])), '');
  assert.equal(a.finish(), 'error');            // item c is missing
  assert.equal(a.add(chunk(9, 2, 0, [4, 5])), '');
  assert.equal(a.finish(), '');
  assert.deepEqual(a.parts(0).map((p) => [...p]), [[1, 2], [3]]);
  assert.deepEqual(a.parts(1), []);
  assert.equal(a.progress(), 1);
});

test('assembler: order, size and id violations', () => {
  const mk = () => C.createAssembler({ id: 1, items: [{ size: 4 }] });
  assert.equal(mk().add(chunk(2, 0, 0, [1])), 'error');           // another transfer
  assert.equal(mk().add(chunk(1, 0, 1, [1])), 'error');           // gap
  assert.equal(mk().add(chunk(1, 1, 0, [1])), 'error');           // wrong item
  assert.equal(mk().add(chunk(1, 0, 0, [1, 2, 3, 4, 5])), 'too_large');
  const a = mk();
  assert.equal(a.add(chunk(1, 0, 0, [1, 2, 3, 4])), '');
  assert.equal(a.add(chunk(1, 0, 4, [5])), 'too_large');           // past the end
  const b = mk();
  assert.equal(b.add(chunk(1, 0, 0, [1, 2])), '');
  assert.equal(b.add(chunk(1, 0, 0, [1, 2])), 'error');            // repeated offset
});

test('isPNG, decodeText and downloadName', () => {
  assert.ok(C.isPNG(PNG));
  assert.ok(!C.isPNG(Uint8Array.from([0xff, 0xd8, 0xff, 0, 0, 0, 0, 0, 0])));
  assert.ok(!C.isPNG(PNG.subarray(0, 8)));
  assert.equal(C.decodeText(new TextEncoder().encode('caf\u00e9')), 'caf\u00e9');
  assert.equal(C.decodeText(Uint8Array.from([0xc3, 0x28])), null);
  assert.equal(C.downloadName('../../etc/passwd'), '_.._etc_passwd');
  assert.equal(C.downloadName('a/b\\c'), 'a_b_c');
  assert.equal(C.downloadName('.hidden'), 'hidden');
  assert.equal(C.downloadName('...'), 'file');
  assert.equal(C.downloadName('x\u0001y'), 'x_y');
});

test('pasteContent: files, else one image, else text', () => {
  const file = (name, type) => ({ name, type });
  const dt = (files, text) => ({ files, getData: (t) => (t === 'text/plain' ? text : '') });
  assert.equal(C.pasteContent(null), null);
  assert.equal(C.pasteContent(dt([], '')), null);
  const t = C.pasteContent(dt([], 'hello'));
  assert.equal(t.kind, 'text');
  assert.deepEqual([...t.sources[0].data], [...new TextEncoder().encode('hello')]);
  assert.equal(C.pasteContent(dt([file('image.png', 'image/png')], 'x')).kind, 'image');
  const f = C.pasteContent(dt([file('a.png', 'image/png'), file('b.txt', 'text/plain')], 'x'));
  assert.equal(f.kind, 'file');
  assert.deepEqual(f.sources.map((s) => s.name), ['a.png', 'b.txt']);
  assert.equal(C.pasteContent(dt([file('doc.pdf', 'application/pdf')], '')).kind, 'file');
});

test('autoCopySupported: Chromium only, never on iPhone or iPad', () => {
  const clip = { write() {}, read() {} };
  assert.equal(C.autoCopySupported({ clipboard: clip, userAgentData: {}, userAgent: 'Mozilla/5.0 (X11; Linux x86_64) Chrome/140' }), true);
  assert.equal(C.autoCopySupported({ clipboard: clip, userAgent: 'Mozilla/5.0 (Macintosh) Version/18.0 Safari/605.1.15' }), false);
  assert.equal(C.autoCopySupported({ clipboard: clip, userAgent: 'Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Firefox/140.0' }), false);
  assert.equal(C.autoCopySupported({ clipboard: clip, userAgentData: {}, userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0) CriOS/140' }), false);
  assert.equal(C.autoCopySupported({ clipboard: clip, userAgentData: {}, platform: 'MacIntel', maxTouchPoints: 5, userAgent: 'Macintosh' }), false);
  assert.equal(C.autoCopySupported({ userAgentData: {} }), false);
  assert.equal(C.autoCopySupported(null), false);
});

// ---------------- controller: client -> host ----------------

test('on open the device restriction is sent (clip_restrict), and again on every change', () => {
  const s = memStorage();
  C.saveDevice(s, { to_host: ['text'], to_client: ['image', 'text'] });
  const { env, ctrl } = started({ storage: s });
  assert.deepEqual(env.json[0], { type: 'clip_restrict', to_host: ['text'], to_client: ['text', 'image'] });
  ctrl.setDevice('to_host', 'file', true);
  assert.deepEqual(lastJSON(env), { type: 'clip_restrict', to_host: ['text', 'file'], to_client: ['text', 'image'] });
  assert.deepEqual(C.loadDevice(s).to_host, ['text', 'file']);
  assert.equal(ctrl.setDevice('to_host', 'html', true), false);
});

test('a kind disabled by the server cannot be enabled by the device', async () => {
  const { env, ctrl } = started({ policy: { ...POLICY, to_host: ['text'] } });
  ctrl.setDevice('to_host', 'image', true);
  assert.deepEqual(ctrl.effective().to_host, ['text']);
  const n = env.json.length;
  assert.equal(await ctrl.send('image', [{ data: PNG }]), false);
  assert.equal(env.json.length, n, 'nothing is offered');
  assert.equal(env.notices.at(-1).en, 'Not sent to the host (image (PNG)): turned off in the settings');
});

test('the device can turn a kind off', async () => {
  const { env, ctrl } = started();
  ctrl.setDevice('to_host', 'text', false);
  assert.equal(await ctrl.send('text', [{ data: new TextEncoder().encode('x') }]), false);
  assert.match(env.notices.at(-1).en, /turned off/);
});

test('sending text: offer, chunks after accept, end, and the paste key only after clip_done', async () => {
  const { env, ctrl } = started();
  const secret = 'the content must not appear anywhere but in the chunks';
  let pasted = 0;
  const p = ctrl.send('text', [{ data: new TextEncoder().encode(secret) }], { after: () => pasted++ });
  const offer = lastJSON(env);
  assert.equal(offer.type, 'clip_offer');
  assert.equal(offer.kind, 'text');
  assert.deepEqual(offer.items, [{ size: secret.length }]);
  assert.ok(offer.id >= 1 && offer.id <= 2 ** 31 - 1);
  assert.equal(env.bin.length, 0, 'no chunk before clip_accept');
  ctrl.onMessage(J({ type: 'clip_accept', id: offer.id }));
  await flush();
  assert.equal(env.bin.length, 1);
  const c = C.parseChunk(env.bin[0]);
  assert.deepEqual({ id: c.id, item: c.item, offset: c.offset }, { id: offer.id, item: 0, offset: 0 });
  assert.equal(new TextDecoder().decode(c.data), secret);
  assert.deepEqual(lastJSON(env), { type: 'clip_end', id: offer.id });
  assert.equal(pasted, 0);
  ctrl.onMessage(J({ type: 'clip_done', id: offer.id }));
  assert.equal(await p, true);
  assert.equal(pasted, 1);
  assert.equal(env.notices.at(-1).en, 'Sent to host: text');
  for (const s of [...env.logs, ...env.notices.map((x) => x.en), ...env.json.map(J)]) {
    assert.ok(!s.includes(secret) && !s.includes(String(secret.length) + ' '), s);
  }
});

test('no paste key for content sent while the connection was interrupted', async () => {
  const { env, ctrl } = started();
  let pasted = 0;
  const send = async (before, during) => {
    before();
    const p = ctrl.send('text', [{ data: new TextEncoder().encode('x') }], { after: () => pasted++ });
    const { id } = lastJSON(env);
    during();
    ctrl.onMessage(J({ type: 'clip_accept', id }));
    await flush();
    ctrl.onMessage(J({ type: 'clip_done', id }));
    assert.equal(await p, true);
  };
  await send(() => {}, () => { ctrl.interrupted(true); ctrl.interrupted(false); });
  await send(() => ctrl.interrupted(true), () => ctrl.interrupted(false));
  assert.equal(pasted, 0);
  assert.match(env.notices.at(-1).en, /not pasted, because the connection/);
  // the same while the page is zoomed
  await send(() => {}, () => { ctrl.held(true); ctrl.held(false); });
  await send(() => ctrl.held(true), () => ctrl.held(false));
  assert.equal(pasted, 0);
  assert.match(env.notices.at(-1).en, /not pasted, because the page/);
  await send(() => {}, () => {});
  assert.equal(pasted, 1);
  // the zoom is found only when the key should be sent
  const p = ctrl.send('text', [{ data: new TextEncoder().encode('x') }], { after: () => false });
  const { id } = lastJSON(env);
  ctrl.onMessage(J({ type: 'clip_accept', id }));
  await flush();
  ctrl.onMessage(J({ type: 'clip_done', id }));
  assert.equal(await p, true);
  assert.match(env.notices.at(-1).en, /not pasted, because the page/);
});

test('sending a large file: 16 KiB chunks, contiguous offsets, waits while 256 KiB are buffered', async () => {
  const { env, ctrl } = started();
  const size = (1 << 20) + 5000;
  const data = new Uint8Array(size).map((_, i) => i & 0xff);
  const blob = new Blob([data]);
  // Every 20th chunk finds the buffer full until waitLow (the bufferedamountlow event) was awaited
  let drained = -1;
  env.buffered = () => (env.bin.length % 20 === 19 && drained !== env.bin.length ? C.MAX_BUFFERED : 0);
  env.waitLow = () => { env.lowCalls++; drained = env.bin.length; return Promise.resolve(); };
  const p = ctrl.send('file', [{ data: blob, name: 'big.bin' }, { data: new Uint8Array(0), name: 'empty' }]);
  const id = lastJSON(env).id;
  assert.deepEqual(lastJSON(env).items, [{ size, name: 'big.bin' }, { size: 0, name: 'empty' }]);
  ctrl.onMessage(J({ type: 'clip_accept', id }));
  await flush(200);
  assert.deepEqual(lastJSON(env), { type: 'clip_end', id });
  assert.equal(env.bin.length, Math.ceil(size / C.CHUNK));
  assert.ok(env.lowCalls > 0, 'waited for the buffer to drain');
  let off = 0;
  for (const b of env.bin) {
    const c = C.parseChunk(b);
    assert.equal(c.item, 0);
    assert.equal(c.offset, off);
    assert.ok(c.data.length <= C.CHUNK);
    assert.equal(c.data[0], off & 0xff);
    off += c.data.length;
  }
  assert.equal(off, size);
  ctrl.onMessage(J({ type: 'clip_done', id, names: ['big (2).bin', 'empty'] }));
  assert.equal(await p, true);
  assert.equal(env.notices.at(-1).en, 'Sent to host: big (2).bin, empty');
  assert.ok(env.logs.every((l) => !l.includes('big')), 'file names are not logged');
});

test('sending is paced at the policy rate after a 256 KiB burst', async () => {
  const rate = 256 << 10;
  const { env, ctrl } = started({ policy: { ...POLICY, rate } });
  const size = 1 << 20;
  const p = ctrl.send('file', [{ data: new Uint8Array(size), name: 'paced.bin' }]);
  const id = lastJSON(env).id;
  ctrl.onMessage(J({ type: 'clip_accept', id }));
  await flush(300);
  assert.deepEqual(lastJSON(env), { type: 'clip_end', id });
  // (1 MiB - 256 KiB) at 256 KiB/s = 3 s of waiting
  assert.ok(Math.abs(env.slept - 3000) <= 70, `slept ${env.slept} ms`);
  ctrl.onMessage(J({ type: 'clip_done', id }));
  assert.equal(await p, true);
});

test('ids of the two directions never collide while both run', async () => {
  const { env, ctrl } = started();
  ctrl.send('text', [{ data: new Uint8Array(1) }]);
  const a = lastJSON(env).id;
  ctrl.fetch('text', async () => {});
  const b = lastJSON(env).id;
  assert.notEqual(a, b);
  ctrl.cancel();
});

test('client -> host: limits, busy, rejection and abort', async () => {
  const { env, ctrl } = started({ policy: { ...POLICY, max_text: 4096, max_files: 2 } });
  assert.equal(await ctrl.send('text', [{ data: new Uint8Array(4097) }]), false);
  assert.match(env.notices.at(-1).en, /too large/);
  assert.equal(await ctrl.send('file', [1, 2, 3].map((i) => ({ data: new Uint8Array(1), name: 'f' + i }))), false);
  assert.match(env.notices.at(-1).en, /too large/);
  assert.equal(await ctrl.send('file', [{ data: new Uint8Array(1), name: 'bad\u0001name' }]), false);
  assert.match(env.notices.at(-1).en, /file name cannot be sent/);
  assert.equal(await ctrl.send('text', [{ data: new Uint8Array(0) }]), false);
  assert.match(env.notices.at(-1).en, /^Nothing to send/);

  const p = ctrl.send('text', [{ data: new Uint8Array(10) }]);
  const id = lastJSON(env).id;
  assert.equal(await ctrl.send('text', [{ data: new Uint8Array(1) }]), false);
  assert.match(env.notices.at(-1).en, /another transfer is in progress/);
  ctrl.onMessage(J({ type: 'clip_reject', id: id + 1, reason: 'busy' })); // not ours: ignored
  ctrl.onMessage(J({ type: 'clip_reject', id, reason: 'locked' }));
  assert.equal(await p, false);
  assert.equal(env.notices.at(-1).en, 'Not sent to the host (text): the host is locked or a password field is in use');

  const q = ctrl.send('image', [{ data: PNG }]);
  const id2 = lastJSON(env).id;
  assert.notEqual(id2, id);
  ctrl.onMessage(J({ type: 'clip_abort', id: id2, reason: 'timeout' }));
  assert.equal(await q, false);
  assert.match(env.notices.at(-1).en, /timed out/);
});

test('client -> host: no progress for 30 s aborts with timeout', async () => {
  const { env, ctrl } = started();
  const p = ctrl.send('text', [{ data: new Uint8Array(3) }]);
  const id = lastJSON(env).id;
  env.fireTimers();
  assert.equal(await p, false);
  assert.deepEqual(lastJSON(env), { type: 'clip_abort', id, reason: 'timeout' });
});

test('nothing is sent before the policy arrives or after the channel closed', async () => {
  const env = fakeEnv();
  const ctrl = C.createController(env);
  assert.equal(await ctrl.send('text', [{ data: new Uint8Array(1) }]), false);
  ctrl.onOpen();
  assert.equal(await ctrl.send('text', [{ data: new Uint8Array(1) }]), false); // no policy yet
  ctrl.onMessage(J({ type: 'clip_policy', policy: POLICY }));
  const p = ctrl.send('text', [{ data: new Uint8Array(1) }]);
  ctrl.onClose();
  assert.equal(await p, false);
  assert.match(env.notices.at(-1).en, /disconnected/);
  assert.equal(ctrl.server(), null);
});

// ---------------- controller: host -> client ----------------

async function receive(ctrl, env, kind, items, chunks, commit) {
  let committed = null;
  const p = ctrl.fetch(kind, commit || (async (c) => { committed = c; }));
  const f = lastJSON(env);
  assert.deepEqual(f, { type: 'clip_fetch', id: f.id, kind });
  ctrl.onMessage(J({ type: 'clip_offer', id: f.id, kind, items }));
  for (const [item, offset, bytes] of chunks) ctrl.onMessage(C.encodeChunk(f.id, item, offset, Uint8Array.from(bytes)).buffer);
  ctrl.onMessage(J({ type: 'clip_end', id: f.id }));
  const ok = await p;
  return { ok, committed: () => committed, id: f.id };
}

test('fetching text: accept, chunks, check, commit, then clip_done', async () => {
  const { env, ctrl } = started();
  const bytes = [...new TextEncoder().encode('h\u00e9llo')];
  const r = await receive(ctrl, env, 'text', [{ size: bytes.length }], [[0, 0, bytes.slice(0, 2)], [0, 2, bytes.slice(2)]]);
  assert.equal(r.ok, true);
  assert.deepEqual(r.committed(), { kind: 'text', text: 'h\u00e9llo' });
  assert.ok(env.json.some((m) => m.type === 'clip_accept' && m.id === r.id));
  assert.deepEqual(lastJSON(env), { type: 'clip_done', id: r.id });
  assert.equal(env.notices.at(-1).en, 'Copied from host: text');
  assert.ok(env.logs.every((l) => !l.includes('llo')));
});

test('fetching an image and files', async () => {
  const { env, ctrl } = started();
  const img = await receive(ctrl, env, 'image', [{ size: PNG.length }], [[0, 0, [...PNG]]]);
  assert.equal(img.ok, true);
  assert.equal(img.committed().blob.type, 'image/png');
  assert.equal(img.committed().blob.size, PNG.length);
  assert.equal(env.notices.at(-1).en, 'Copied from host: image (PNG)');
  const files = await receive(ctrl, env, 'file', [{ size: 2, name: 'a.txt' }, { size: 0, name: 'e' }, { size: 1, name: 'b.csv' }],
    [[0, 0, [1, 2]], [2, 0, [3]]]);
  assert.equal(files.ok, true);
  assert.deepEqual(files.committed().files.map((f) => [f.name, f.blob.size]), [['a.txt', 2], ['e', 0], ['b.csv', 1]]);
  assert.equal(env.notices.at(-1).en, 'Downloaded from host: a.txt, e, b.csv');
});

test('host -> client: received content is checked before anything is committed', async () => {
  const { env, ctrl } = started();
  const cases = [
    ['text', [{ size: 2 }], [[0, 0, [0xc3, 0x28]]], 'error'],      // invalid UTF-8
    ['image', [{ size: 9 }], [[0, 0, [0xff, 0xd8, 0xff, 0, 0, 0, 0, 0, 0]]], 'error'], // not a PNG
    // a PNG header of 65535 x 65535 pixels
    ['image', [{ size: 24 }], [[0, 0, [...PNG, 0x49, 0x48, 0x44, 0x52, 0, 0, 0xff, 0xff, 0, 0, 0xff, 0xff]]], 'error'],
    ['text', [{ size: 4 }], [[0, 0, [65, 66]]], 'error'],          // ended early
    ['text', [{ size: 2 }], [[0, 1, [65]]], 'error'],              // gap
    ['text', [{ size: 2 }], [[0, 0, [65, 66, 67]]], 'too_large'],  // more than offered
  ];
  for (const [kind, items, chunks, reason] of cases) {
    let called = false;
    const r = await receive(ctrl, env, kind, items, chunks, async () => { called = true; });
    assert.equal(r.ok, false, `${kind} ${reason}`);
    assert.equal(called, false, 'nothing committed');
    const abort = env.json.find((m) => m.type === 'clip_abort' && m.id === r.id);
    assert.deepEqual(abort, { type: 'clip_abort', id: r.id, reason });
    assert.ok(!env.json.some((m) => m.type === 'clip_done' && m.id === r.id));
  }
});

test('host -> client: an offer beyond the limits or of another kind is rejected', async () => {
  const { env, ctrl } = started({ policy: { ...POLICY, max_image: 100 } });
  let p = ctrl.fetch('image', async () => { throw new Error('must not be called'); });
  let id = lastJSON(env).id;
  ctrl.onMessage(J({ type: 'clip_offer', id, kind: 'image', items: [{ size: 101 }] }));
  assert.equal(await p, false);
  assert.deepEqual(lastJSON(env), { type: 'clip_reject', id, reason: 'too_large' });
  p = ctrl.fetch('text', async () => { throw new Error('must not be called'); });
  id = lastJSON(env).id;
  ctrl.onMessage(J({ type: 'clip_offer', id, kind: 'image', items: [{ size: 10 }] }));
  assert.equal(await p, false);
  assert.deepEqual(lastJSON(env), { type: 'clip_reject', id, reason: 'invalid' });
  // chunks before the offer was accepted
  p = ctrl.fetch('text', async () => {});
  id = lastJSON(env).id;
  ctrl.onMessage(C.encodeChunk(id, 0, 0, Uint8Array.from([1])).buffer);
  assert.equal(await p, false);
  assert.deepEqual(lastJSON(env), { type: 'clip_abort', id, reason: 'error' });
});

test('host -> client: rejection reasons, quiet automatic copies, write failures and the stall timeout', async () => {
  const { env, ctrl } = started();
  let p = ctrl.fetch('text', async () => {});
  ctrl.onMessage(J({ type: 'clip_reject', id: lastJSON(env).id, reason: 'secret' }));
  assert.equal(await p, false);
  assert.equal(env.notices.at(-1).en, 'Not received from the host (text): marked as secret by the application');
  const n = env.notices.length;
  p = ctrl.fetch('text', async () => {}, { quiet: true });
  ctrl.onMessage(J({ type: 'clip_reject', id: lastJSON(env).id, reason: 'empty' }));
  assert.equal(await p, false);
  assert.equal(env.notices.length, n, 'an automatic copy of nothing is not announced');
  const r = await receive(ctrl, env, 'text', [{ size: 1 }], [[0, 0, [65]]], async () => { throw new Error('denied'); });
  assert.equal(r.ok, false);
  assert.ok(env.json.some((m) => m.type === 'clip_abort' && m.id === r.id && m.reason === 'error'));
  assert.equal(env.notices.at(-1).en, 'Not received from the host (text): cannot write to the clipboard of this device');
  p = ctrl.fetch('image', async () => {});
  const id = lastJSON(env).id;
  env.fireTimers();
  assert.equal(await p, false);
  assert.deepEqual(lastJSON(env), { type: 'clip_abort', id, reason: 'timeout' });
});

test('host -> client: a kind turned off is not fetched; one fetch at a time', async () => {
  const { env, ctrl } = started({ policy: { ...POLICY, to_client: ['text'] } });
  assert.equal(await ctrl.fetch('file', async () => {}), false);
  assert.match(env.notices.at(-1).en, /turned off/);
  const p = ctrl.fetch('text', async () => {});
  assert.equal(await ctrl.fetch('text', async () => {}), false);
  assert.match(env.notices.at(-1).en, /another transfer/);
  ctrl.cancel();
  assert.equal(await p, false);
});

test('clip_available is passed on (no content); secret announcements carry nothing', () => {
  const { env, ctrl } = started();
  ctrl.onMessage(J({ type: 'clip_available', kind: 'file', items: [{ size: 5, name: 'r.pdf' }] }));
  assert.deepEqual(env.availables.at(-1), { kind: 'file', items: [{ size: 5, name: 'r.pdf' }], secret: false, manual: false });
  assert.equal(I.text(C.notices.available(ctrl.available()), true), 'Host clipboard: files (1)');
  ctrl.onMessage(J({ type: 'clip_available', secret: true }));
  assert.deepEqual(ctrl.available(), { kind: '', items: [], secret: true });
  ctrl.onMessage(J({ type: 'clip_available' }));
  assert.deepEqual(ctrl.available(), { kind: '', items: [], secret: false, manual: false });
  assert.ok(env.logs.every((l) => !l.includes('r.pdf')));
});

test('clip_available with "manual" (the gateway trusts the helper less) is kept as such', () => {
  const { ctrl } = started();
  ctrl.onMessage(J({ type: 'clip_available', kind: 'text', items: [{ size: 5 }], manual: true }));
  assert.equal(ctrl.available().manual, true);
  assert.equal(C.parseControl(J({ type: 'clip_available', manual: 'yes' })), null);
  assert.equal(C.parseControl(J({ type: 'clip_fetch', id: 1, kind: 'text', manual: true })), null);
});

test('a download names its files, unless the helper is trusted less', async () => {
  for (const [manual, want] of [[undefined, 'Downloaded from host: a text.txt'], [true, 'Downloaded from host: files (1)']]) {
    const { env, ctrl } = started();
    ctrl.onMessage(J({ type: 'clip_available', kind: 'file', items: [{ size: 0, name: 'a text.txt' }], manual }));
    let saved;
    const p = ctrl.fetch('file', async (c) => { saved = c.files.map((f) => f.name); });
    const id = lastJSON(env).id;
    ctrl.onMessage(J({ type: 'clip_offer', id, kind: 'file', items: [{ size: 0, name: 'a text.txt' }] }));
    ctrl.onMessage(J({ type: 'clip_end', id }));
    assert.equal(await p, true);
    assert.deepEqual(saved, ['a text.txt']);
    assert.equal(env.notices.at(-1).en, want);
  }
});

test('invalid messages from the gateway are ignored', () => {
  const { env, ctrl } = started();
  const before = env.json.length;
  ctrl.onMessage('{"type":"clip_done","id":1,"evil":1}');
  ctrl.onMessage(new Uint8Array(3).buffer);
  assert.equal(env.json.length, before);
  assert.ok(env.logs.includes('clip invalid message'));
});

test('the host state line: each condition, kinds and counts only', () => {
  const ALL = ['text', 'image', 'file'];
  const base = { server: POLICY, device: { to_host: ALL, to_client: ALL }, scene: 'normal', auto: true, available: null };
  const st = (o) => C.hostState({ ...base, ...o });
  assert.equal(st({ server: null }), null);
  assert.equal(st({ server: { ...POLICY, to_client: [] } }).code, 'off-server');
  assert.equal(st({ device: { to_host: ALL, to_client: [] } }).code, 'off-device');
  // kinds the server disabled do not count as on for the device
  assert.equal(st({ server: { ...POLICY, to_client: ['file'] }, device: { to_host: ALL, to_client: ['text'] } }).code, 'off-device');
  assert.equal(st({ scene: 'locked' }).code, 'locked');
  assert.equal(st({ scene: 'unknown' }).code, 'unknown');
  // a password field does not pause copies from the host
  assert.equal(st({ scene: 'password' }).code, 'auto+tap');
  assert.equal(I.text(st({}).message, true),
    'From the host: copied here automatically (text, images); files with the button in the HUD bar. Waiting: none');
  assert.equal(st({ device: { to_host: ALL, to_client: ['text', 'image'] } }).code, 'auto');
  assert.equal(I.text(st({ auto: false }).message, true),
    'From the host: when the host copies (text, images, files), a button appears in the HUD bar. Waiting: none');
  // waiting: the kind and the number of files, never names, contents or sizes
  const files = { id: 1, kind: 'file', items: [{ name: 'secret-plan.pdf', size: 12345 }, { name: 'b.csv', size: 9 }], secret: false };
  const f = st({ auto: false, available: files });
  assert.equal(f.waiting, 'file');
  const shown = I.text(f.message, true);
  assert.match(shown, /Waiting: files \(2\)$/);
  assert.doesNotMatch(shown, /secret-plan|b\.csv|12345/);
  assert.equal(I.text(st({ available: { id: 2, kind: 'text', items: [{ size: 99 }], secret: false } }).message, true).endsWith('Waiting: text'), true);
  assert.equal(st({ available: { id: 3, kind: 'text', items: [], secret: true } }).waiting, 'secret');
  // a kind this device turned off is not shown as waiting
  assert.equal(st({ device: { to_host: ALL, to_client: ['file'] }, available: { id: 4, kind: 'text', items: [{ size: 1 }], secret: false } }).waiting, 'none');
  const ja = require('../i18n/ja.js');
  global.Y2I18nCatalog = { ja };
  try {
    I.setLang('ja');
    const kinds = ja['{a}, {b}, {c}'].replace('{a}', ja.text).replace('{b}', ja.images).replace('{c}', ja.files);
    const how = ja['From the host: when the host copies ({tap}), a button appears in the HUD bar'].replace('{tap}', kinds);
    const waiting = ja['Waiting: files ({n})'].replace('{n}', '2');
    assert.equal(I.text(f.message), ja['{how}. {waiting}'].replace('{how}', how).replace('{waiting}', waiting));
  } finally {
    I.setLang('en');
    delete global.Y2I18nCatalog;
  }
});

// ---------------- reading this device's clipboard (createAsk) ----------------

function askEnv(opts) {
  const e = { seen: [], reads: [], perm: 'prompt', timers: new Map(), next: 1, ...opts,
    read() { e.seen.push('read'); return new Promise((ok, no) => e.reads.push({ ok, no })); },
    permission: async () => e.perm,
    hint(on) { e.seen.push(on ? 'hint' : 'no hint'); },
    panel(s) { e.seen.push('panel ' + s); },
    setTimer(f, ms) { const h = e.next++; e.timers.set(h, { f, ms }); return h; },
    clearTimer(h) { e.timers.delete(h); },
    fire(ms) { for (const [h, t] of [...e.timers]) if (t.ms === ms) { e.timers.delete(h); t.f(); } },
    take() { const s = e.seen; e.seen = []; return s; },
  };
  return e;
}

test('reading: the hint waits a moment, and is not shown for a quick or an allowed read', async () => {
  const e = askEnv();
  const a = C.createAsk(e);
  a.press(); // only for browsers that stop the page
  let p = a.run();
  assert.deepEqual(e.take(), ['read'], 'the read starts inside the click');
  e.reads.pop().ok('text');
  assert.equal(await p, 'text');
  assert.deepEqual([e.take(), e.timers.size], [[], 0]);
  p = a.run();
  await flush();
  e.fire(C.ASK_DELAY_MS);
  e.reads.pop().ok(null);
  assert.equal(await p, null, 'an empty clipboard');
  assert.deepEqual(e.take(), ['read', 'hint', 'no hint']);
  e.perm = 'granted';
  p = a.run();
  await flush();
  assert.equal(e.timers.size, 0, 'allowed for good: no hint however slow');
  e.reads.pop().ok('x');
  await p;
  assert.deepEqual(e.take(), ['read']);
});

test('reading: when the page stops during the question, the hint comes with the press, before the read', async () => {
  const e = askEnv({ freezes: true });
  const a = C.createAsk(e);
  a.press();
  a.release();
  const p = a.run();
  assert.deepEqual(e.take(), ['hint', 'read']);
  assert.equal(e.timers.size, 0, 'the release does not take the hint away once the click came');
  e.reads.pop().ok('x');
  assert.equal(await p, 'x');
  assert.deepEqual(e.take(), ['no hint']);
  a.press(); a.cancel();
  assert.deepEqual(e.take(), ['hint', 'no hint']);
  a.press(); a.release();
  for (const t of [...e.timers.values()]) t.f(); // no click followed (a long press)
  assert.deepEqual(e.take(), ['hint', 'no hint']);
});

test('reading: refused, refused again, blocked; closing and a successful read start over', async () => {
  const e = askEnv();
  const a = C.createAsk(e);
  const refuse = async (perm) => {
    e.perm = perm || 'prompt';
    const p = a.run();
    e.reads.pop().no(new Error('refused'));
    assert.equal(await p, undefined);
    return e.take().filter((s) => s !== 'read');
  };
  assert.deepEqual(await refuse(), ['panel refused']);
  assert.deepEqual(await refuse(), ['panel ', 'panel again']);
  assert.deepEqual(await refuse('denied'), ['panel ', 'panel blocked']);
  assert.deepEqual(await refuse(''), ['panel ', 'panel again'], 'the permission is not known');
  a.close();
  assert.deepEqual(e.take(), ['panel ']);
  assert.deepEqual(await refuse(), ['panel refused']);
  const p = a.run();
  e.reads.pop().ok('x');
  await p;
  e.take();
  assert.deepEqual(await refuse(), ['panel refused']);
  e.fire(C.ASK_REFUSED_MS);
  assert.deepEqual([e.take(), e.timers.size], [['panel '], 0]);
  a.stay();
  assert.equal(e.timers.size, 0, 'nothing is shown');
  await refuse();
  const [old] = e.timers.keys();
  a.stay();
  assert.deepEqual([e.take(), e.timers.size, e.timers.has(old)], [[], 1, false], 'the time starts again');
  a.close();
  e.take();
  e.read =() => { throw new Error('no such function'); };
  assert.equal(await a.run(), undefined);
  assert.deepEqual(e.take(), ['panel refused']);
});

test('reading: of two reads at once, only one is sent and only the newest reports a refusal', async () => {
  const e = askEnv();
  const a = C.createAsk(e);
  const p1 = a.run(), p2 = a.run();
  e.reads[0].no(new Error('replaced'));
  assert.equal(await p1, undefined);
  assert.deepEqual(e.take(), ['read', 'read']);
  e.reads[1].ok('x');
  assert.equal(await p2, 'x');
  const p3 = a.run(), p4 = a.run();
  e.reads[2].ok('y');
  assert.equal(await p3, 'y');
  e.reads[3].ok('y');
  assert.equal(await p4, undefined, 'already sent');
  assert.ok(!e.take().some((s) => s.startsWith('panel')));
});

test('reading: the texts by browser, in both languages', () => {
  const ja = require('../i18n/ja.js');
  const iphone = 'Mozilla/5.0 (iPhone; CPU iPhone OS 26_0 like Mac OS X) AppleWebKit/605.1.15';
  assert.equal(C.askFamily({ userAgent: iphone + ' Version/26.0 Mobile Safari/604.1' }), 'webkit');
  assert.equal(C.askFamily({ userAgent: iphone + ' FxiOS/140.0 Mobile Safari/604.1' }), 'webkit');
  assert.equal(C.askFamily({ userAgent: 'Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0' }), 'firefox');
  assert.equal(C.askFamily({ userAgent: 'Chrome', userAgentData: {} }), 'chromium');
  for (const family of ['webkit', 'firefox', 'chromium']) {
    for (const state of ['waiting', 'refused', 'again', 'blocked']) {
      for (const touch of [true, false]) assert.ok(ja[C.askMessage(state, { family, touch }).key], `${family} ${state}`);
    }
  }
  assert.match(C.askMessage('again', { family: 'webkit', touch: true }).key, /box below/);
  for (const s of ['', 'waiting', 'refused', 'again', 'blocked']) {
    assert.equal(C.askBox(s, true), s === 'again' || s === 'blocked', s);
    assert.ok(!C.askBox(s, false), s);
  }
  assert.match(I.text(C.askMessage('waiting', { family: 'webkit' }), true), /"Paste"/);
  assert.match(I.text(C.askMessage('waiting', { family: 'chromium' }), true), /"Allow"/);
  assert.match(I.text(C.askMessage('again', { family: 'webkit', mac: true }), true), /⌘V/);
});

test('reading: the message stays clear of the bubble, then of the HUD, inside the visible area', () => {
  const size = { w: 280, h: 60 };
  const hit = (p, o) => p.left < o.r && o.l < p.left + size.w && p.top < o.b && o.t < p.top + size.h;
  for (const [w, h, hud] of [[390, 664, { l: 0, t: 420, r: 390, b: 664 }], [667, 375, { l: 380, t: 8, r: 659, b: 300 }], [1280, 800, { l: 900, t: 8, r: 1272, b: 260 }]]) {
    const area = { l: 0, t: 0, r: w, b: h };
    for (let x = hud.l + 20; x < hud.r; x += 40) {
      for (let y = hud.t + 20; y < hud.b; y += 40) {
        const p = C.askPlace(size, area, { x, y }, [hud], true);
        assert.ok(p.left >= 0 && p.top >= 0 && p.left + size.w <= w && p.top + size.h <= h, `${w}x${h} ${x},${y}: outside`);
        assert.ok(!hit(p, { l: x - C.BUBBLE_X, r: x + C.BUBBLE_X, t: y - C.BUBBLE_Y, b: y + C.BUBBLE_Y }), `${w}x${h} ${x},${y}: under the bubble`);
        assert.ok(!hit(p, hud), `${w}x${h} ${x},${y}: over the HUD`);
      }
    }
  }
  // No room at all: still inside
  assert.deepEqual(C.askPlace(size, { l: 0, t: 0, r: 200, b: 50 }, { x: 10, y: 10 }, []), { left: 8, top: 8 });
});

test('notifications are translated (English and Japanese)', () => {
  const ja = require('../i18n/ja.js');
  global.Y2I18nCatalog = { ja };
  try {
    const m = C.notices.sent('image');
    assert.equal(I.text(m, true), 'Sent to host: image (PNG)');
    I.setLang('ja');
    assert.equal(I.text(m), ja['Sent to host: {what}'].replace('{what}', ja['image (PNG)']));
    assert.equal(I.text(C.notices.downloaded(['a.pdf', 'b.csv'])), ja['Downloaded from host: {names}'].replace('{names}', 'a.pdf, b.csv'));
  } finally {
    I.setLang('en');
    delete global.Y2I18nCatalog;
  }
});
