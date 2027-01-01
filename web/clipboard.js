// Clipboard sharing between this device and the host (docs/CLIPBOARD.md sections 2 and 4).
//
// - Pure functions (message validation, chunk layout, policy, reassembly) and a controller that runs the protocol on
//   the `clipboard` DataChannel. Both work without a DOM (unit tests in web/test/clipboard.test.js); the controller
//   reaches the channel, the screen and the device's clipboard only through the env object it is given.
// - createBrowser wires the controller to the page: the paste event, drag and drop, the file picker, the HUD buttons,
//   navigator.clipboard and browser downloads (used by web/app.js).
// - Privacy: contents, sizes, lengths and file names are never logged and never sent anywhere but to the host as the
//   transfer itself. File names are shown on screen only (notifications). The self-test log lines (selftest mode only)
//   carry kinds and counts, never names or sizes.
// - Nothing is written to this device's clipboard (and nothing is downloaded) before a transfer has completed and was
//   checked: sizes against the offer and the limits, chunk order, UTF-8 for text, the PNG signature for images.
//
// Loaded with <script> it defines window.Y2Clipboard; required from Node it sets module.exports (unit tests).
(function (root) {
  'use strict';

  const msg = (key, vars) => ({ key, vars: vars || null });

  const KINDS = ['text', 'image', 'file'];
  const DIRS = ['to_host', 'to_client'];
  const CHUNK = 16 << 10;              // data bytes per chunk
  const HEADER = 4 + 2 + 8;            // id, item index, offset (big-endian)
  const MAX_BUFFERED = 256 << 10;      // at most this much waits in the DataChannel's buffer
  const LOW_WATER = 64 << 10;          // bufferedAmountLowThreshold: sending resumes below this
  const READ_SIZE = 1 << 20;           // bytes read from a Blob at a time (split into chunks)
  const MAX_ID = 2 ** 31 - 1;
  const MAX_ITEMS = 100;
  const MAX_NAME_BYTES = 255;
  const MAX_CONTROL = 60 << 10;
  const MAX_ITEM_SIZE = 16 * 2 ** 30;  // ipc.MaxClipTotal
  const STALL_MS = 30000;              // no progress for this long aborts a transfer (the gateway does the same)
  const DEVICE_KEY = 'y2-remote.clipboard';
  const REJECT_REASONS = ['disabled', 'too_large', 'busy', 'locked', 'no_space', 'invalid', 'empty', 'secret'];
  const ABORT_REASONS = ['canceled', 'timeout', 'too_large', 'locked', 'disconnected', 'error'];
  // Ranges of the policy limits (ipc.ClipPolicy.Validate)
  const LIMITS = {
    max_text: [1, 16 << 20], max_image: [1, 256 << 20], max_file: [1, 4 * 2 ** 30], max_files: [1, MAX_ITEMS],
    max_total: [1, 16 * 2 ** 30], rate: [256 << 10, 100 << 20],
  };
  const PNG_SIGNATURE = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a];

  // ---------------- Validation ----------------

  const isInt = (v, lo, hi) => Number.isSafeInteger(v) && v >= lo && v <= hi;
  const isObj = (v) => v !== null && typeof v === 'object' && !Array.isArray(v);
  const onlyKeys = (o, keys) => Object.keys(o).every((k) => keys.includes(k));

  function utf8Len(s) {
    let n = 0;
    for (const ch of s) {
      const c = ch.codePointAt(0);
      n += c < 0x80 ? 1 : c < 0x800 ? 2 : c < 0x10000 ? 3 : 4;
    }
    return n;
  }

  // validName reports whether a file name may be carried in a message (ipc.ValidClipName): 1 to 255 UTF-8 bytes,
  // well-formed (no lone surrogates), no control characters
  function validName(s) {
    if (typeof s !== 'string' || s === '') return false;
    if (/[\u0000-\u001f\u007f-\u009f]/.test(s)) return false;
    if (/[\ud800-\udbff](?![\udc00-\udfff])|(?<![\ud800-\udbff])[\udc00-\udfff]/.test(s)) return false;
    return utf8Len(s) <= MAX_NAME_BYTES;
  }

  function validKindList(l) {
    return Array.isArray(l) && l.every((k) => KINDS.includes(k)) && new Set(l).size === l.length;
  }

  // validPolicy checks a clip_policy's policy object (no unknown fields, kinds, limits in range)
  function validPolicy(p) {
    if (!isObj(p) || !onlyKeys(p, ['to_host', 'to_client', ...Object.keys(LIMITS)])) return false;
    if (!validKindList(p.to_host) || !validKindList(p.to_client)) return false;
    return Object.entries(LIMITS).every(([k, [lo, hi]]) => isInt(p[k], lo, hi));
  }

  // Field rules per message type (the same as ipc clipRules): 'req' must be present, 'opt' may be present, absent
  // fields must not be there. Presence follows Go's omitempty (0, '', false and null count as absent)
  const RULES = {
    clip_policy: { policy: 'req' },
    clip_offer: { id: 'req', kind: 'req', items: 'req' },
    clip_available: { kind: 'opt', items: 'opt', secret: 'opt', manual: 'opt' }, // manual: from the gateway, not the helper
    clip_accept: { id: 'req' },
    clip_end: { id: 'req' },
    clip_done: { id: 'req', names: 'opt' },
    clip_reject: { id: 'req', reason: 'req' },
    clip_abort: { id: 'req', reason: 'req' },
    clip_fetch: { id: 'req', kind: 'req' },
  };
  const FIELDS = ['id', 'kind', 'items', 'reason', 'names', 'secret', 'manual', 'policy'];
  const present = (v) => v !== undefined && v !== null && v !== 0 && v !== '' && v !== false;

  function validItems(kind, items) {
    if (!KINDS.includes(kind) || !Array.isArray(items) || items.length === 0 || items.length > MAX_ITEMS) return false;
    if (kind !== 'file' && items.length !== 1) return false;
    return items.every((it) => isObj(it) && onlyKeys(it, ['size', 'name']) &&
      isInt(it.size, kind === 'file' ? 0 : 1, MAX_ITEM_SIZE) &&
      (kind === 'file' ? validName(it.name) : it.name === undefined || it.name === ''));
  }

  // parseControl parses and validates a clipboard JSON message. Returns the message or null (invalid)
  function parseControl(text) {
    if (typeof text !== 'string' || text.length > MAX_CONTROL) return null;
    let m;
    try { m = JSON.parse(text); } catch (_) { return null; }
    if (!isObj(m) || typeof m.type !== 'string') return null;
    const r = RULES[m.type];
    if (!r || !onlyKeys(m, ['type', ...FIELDS])) return null;
    for (const f of FIELDS) {
      const rule = r[f];
      if (rule === 'opt') continue;
      if ((rule === 'req') !== present(m[f])) return null;
    }
    if (present(m.id) && !isInt(m.id, 1, MAX_ID)) return null;
    switch (m.type) {
      case 'clip_policy':
        return validPolicy(m.policy) ? m : null;
      case 'clip_offer':
        return validItems(m.kind, m.items) ? m : null;
      case 'clip_available':
        if ((present(m.secret) && m.secret !== true) || (present(m.manual) && m.manual !== true)) return null;
        if (!present(m.kind)) return present(m.items) ? null : m;
        return validItems(m.kind, m.items) ? m : null;
      case 'clip_done':
        if (m.names === undefined || m.names === null) return m;
        return Array.isArray(m.names) && m.names.length <= MAX_ITEMS && m.names.every(validName) ? m : null;
      case 'clip_reject':
        return REJECT_REASONS.includes(m.reason) ? m : null;
      case 'clip_abort':
        return ABORT_REASONS.includes(m.reason) ? m : null;
      case 'clip_fetch':
        return KINDS.includes(m.kind) ? m : null;
      default:
        return m;
    }
  }

  // ---------------- Chunks ----------------

  // encodeChunk builds the binary chunk layout (ipc.AppendClipChunk)
  function encodeChunk(id, item, offset, data) {
    const out = new Uint8Array(HEADER + data.length);
    const v = new DataView(out.buffer);
    v.setUint32(0, id);
    v.setUint16(4, item);
    v.setBigUint64(6, BigInt(offset));
    out.set(data, HEADER);
    return out;
  }

  // parseChunk reads a binary chunk (ArrayBuffer or a typed array). Returns { id, item, offset, data } or null
  function parseChunk(buf) {
    const b = buf instanceof Uint8Array ? buf : ArrayBuffer.isView(buf) ? new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength) : new Uint8Array(buf);
    if (b.length <= HEADER || b.length > HEADER + CHUNK) return null;
    const v = new DataView(b.buffer, b.byteOffset, b.byteLength);
    const id = v.getUint32(0);
    const item = v.getUint16(4);
    const off = v.getBigUint64(6);
    if (id < 1 || id > MAX_ID || item >= MAX_ITEMS || off > BigInt(MAX_ITEM_SIZE)) return null;
    return { id, item, offset: Number(off), data: b.subarray(HEADER) };
  }

  // ---------------- Policy and the device restriction ----------------

  const canonical = (l) => KINDS.filter((k) => l.includes(k));

  function allKinds() { return { to_host: KINDS.slice(), to_client: KINDS.slice() }; }

  // effective is what this device may do: the server policy's lists intersected with the device restriction
  function effective(server, device) {
    if (!server) return { to_host: [], to_client: [] };
    const d = device || allKinds();
    return {
      to_host: canonical(server.to_host.filter((k) => d.to_host.includes(k))),
      to_client: canonical(server.to_client.filter((k) => d.to_client.includes(k))),
    };
  }

  function maxSize(p, kind) {
    return kind === 'text' ? p.max_text : kind === 'image' ? p.max_image : p.max_file;
  }

  // checkItems checks items against the policy limits (ipc.ClipPolicy.CheckItems): '' or 'too_large'
  function checkItems(p, kind, items) {
    if (kind === 'file' && items.length > p.max_files) return 'too_large';
    let total = 0;
    for (const it of items) {
      if (it.size > maxSize(p, kind)) return 'too_large';
      total += it.size;
    }
    return total > p.max_total ? 'too_large' : '';
  }

  // The device restriction (which kinds this device allows per direction), saved per device. Default: everything
  function loadDevice(storage) {
    try {
      const v = JSON.parse(storage.getItem(DEVICE_KEY) || 'null');
      if (isObj(v) && validKindList(v.to_host) && validKindList(v.to_client)) {
        return { to_host: canonical(v.to_host), to_client: canonical(v.to_client) };
      }
    } catch (_) { /* unreadable: the default */ }
    return allKinds();
  }

  function saveDevice(storage, d) {
    try {
      storage.setItem(DEVICE_KEY, JSON.stringify({ to_host: d.to_host, to_client: d.to_client }));
      return true;
    } catch (_) {
      return false; // private browsing and the like: the in-memory value is used
    }
  }

  // ---------------- Reassembly (host -> this device) ----------------

  // createAssembler collects the chunks of an accepted offer. Items arrive in order, each from offset 0 without gaps,
  // never past the announced size. add returns '' or the clip_abort reason; finish returns '' when every item is
  // complete
  function createAssembler(offer) {
    const sizes = offer.items.map((it) => it.size);
    const parts = sizes.map(() => []);
    let item = 0, got = 0, total = 0;
    const want = sizes.reduce((a, b) => a + b, 0);
    function advance() {
      while (item < sizes.length && got === sizes[item]) { item++; got = 0; }
    }
    return {
      add(c) {
        if (c.id !== offer.id) return 'error';
        advance();
        if (item >= sizes.length) return 'too_large';
        if (c.item !== item || c.offset !== got) return 'error';
        if (got + c.data.length > sizes[item]) return 'too_large';
        parts[item].push(c.data.slice()); // a copy: the message buffer is not kept
        got += c.data.length;
        total += c.data.length;
        return '';
      },
      finish() {
        advance();
        return item === sizes.length ? '' : 'error';
      },
      progress() { return want ? total / want : 1; },
      parts(i) { return parts[i]; },
    };
  }

  function concat(parts) {
    const n = parts.reduce((a, p) => a + p.length, 0);
    const out = new Uint8Array(n);
    let o = 0;
    for (const p of parts) { out.set(p, o); o += p.length; }
    return out;
  }

  function isPNG(bytes) {
    return bytes.length > PNG_SIGNATURE.length && PNG_SIGNATURE.every((b, i) => bytes[i] === b);
  }

  // pngTooBig: the header (IHDR) asks for more pixels than MAX_PIXELS. The browser decodes an image to put it on the
  // clipboard, and a small file can hold a huge picture (the same limit as ipc/clipshare)
  const MAX_PIXELS = 100e6;
  function pngTooBig(bytes) {
    if (bytes.length < 24) return false;
    const v = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    return v.getUint32(16) * v.getUint32(20) > MAX_PIXELS;
  }

  // decodeText decodes received text: valid UTF-8 only (otherwise null)
  function decodeText(bytes) {
    try {
      return new TextDecoder('utf-8', { fatal: true }).decode(bytes);
    } catch (_) {
      return null;
    }
  }

  // downloadName makes a received file name safe to offer as a download name (the browser sanitizes it again)
  function downloadName(name) {
    const s = String(name).replace(/[\u0000-\u001f\u007f-\u009f/\\:*?"<>|]/g, '_').replace(/^[.\s]+/, '').trim();
    return s || 'file';
  }

  // ---------------- Notifications ----------------

  function what(kind, names) {
    if (kind === 'text') return msg('text');
    if (kind === 'image') return msg('image (PNG)');
    return names && names.length ? names.join(', ') : msg('files');
  }

  const REASONS = {
    disabled: msg('turned off in the settings'),
    too_large: msg('too large'),
    busy: msg('another transfer is in progress'),
    locked: msg('the host is locked or a password field is in use'),
    no_space: msg('not enough free space on the host'),
    invalid: msg('not accepted by the host'),
    empty: msg('the host clipboard is empty'),
    secret: msg('marked as secret by the application'),
    canceled: msg('canceled'),
    timeout: msg('timed out'),
    disconnected: msg('disconnected'),
    error: msg('an error occurred'),
    write: msg('cannot write to the clipboard of this device'),
    name: msg('a file name cannot be sent (too long or with control characters)'),
  };
  const reasonMsg = (r) => REASONS[r] || REASONS.error;

  const notices = {
    sent: (kind, names) => msg('Sent to host: {what}', { what: what(kind, names) }),
    sentNoKey: (kind) => msg('Sent to the host\'s clipboard ({what}), but not pasted, because the connection was interrupted. Paste it on the host.', { what: what(kind) }),
    sentZoomed: (kind) => msg('Sent to the host\'s clipboard ({what}), but not pasted, because the page was zoomed. Paste it on the host.', { what: what(kind) }),
    copied: (kind) => msg('Copied from host: {what}', { what: what(kind) }),
    downloaded: (names) => msg('Downloaded from host: {names}', { names: names.join(', ') }),
    downloadedN: (n) => msg('Downloaded from host: files ({n})', { n }),
    notSent: (kind, names, reason) => msg('Not sent to the host ({what}): {reason}', { what: what(kind, names), reason: reasonMsg(reason) }),
    notReceived: (kind, reason) => msg('Not received from the host ({what}): {reason}', { what: what(kind), reason: reasonMsg(reason) }),
    available: (a) => (a.kind === 'file' ? msg('Host clipboard: files ({n})', { n: a.items.length })
      : msg('Host clipboard: {what}', { what: what(a.kind) })),
    secret: () => msg('Host clipboard not shared: marked as secret by the application'),
    nothing: () => msg('Nothing to send: the clipboard of this device has no text, image or files'),
    sending: (p) => msg('Sending to host… {percent}%', { percent: Math.floor(p * 100) }),
    receiving: (p) => msg('Receiving from host… {percent}%', { percent: Math.floor(p * 100) }),
  };

  // hostState is the line shown all the time in the clipboard row: what happens with what is copied on the host (host
  // -> this device). It names kinds and a file count only, never contents, names or sizes (like the bar). s:
  //   server     the server policy (null before it arrived: nothing is shown)
  //   device     this device's restriction ({ to_host, to_client })
  //   scene      the helper's input scene ('normal', 'locked', 'password', 'unknown')
  //   auto       whether this browser copies automatically (Chromium); files always need a tap
  //   available  the newest announcement not yet copied or downloaded (null when none)
  // Returns null or { code, waiting, message }: code and waiting are for the self-test (no contents either).
  const KIND_NOUN = { text: msg('text'), image: msg('images'), file: msg('files') };
  function kindList(kinds) {
    const n = kinds.map((k) => KIND_NOUN[k]);
    if (n.length === 1) return n[0];
    if (n.length === 2) return msg('{a}, {b}', { a: n[0], b: n[1] });
    return msg('{a}, {b}, {c}', { a: n[0], b: n[1], c: n[2] });
  }
  function hostState(s) {
    if (!s.server) return null;
    const server = s.server.to_client || [];
    if (!server.length) return { code: 'off-server', waiting: '', message: msg('From the host: turned off on the server') };
    const eff = server.filter((k) => (s.device.to_client || []).includes(k));
    if (!eff.length) return { code: 'off-device', waiting: '', message: msg('From the host: turned off on this device ("To this device" below)') };
    if (s.scene === 'locked') return { code: 'locked', waiting: '', message: msg('From the host: paused while the host is locked') };
    if (s.scene === 'unknown') return { code: 'unknown', waiting: '', message: msg('From the host: paused (the host may be locked or asking for a password)') };
    const autoKinds = s.auto ? eff.filter((k) => k !== 'file') : [];
    const tapKinds = eff.filter((k) => !autoKinds.includes(k));
    let code, how;
    if (autoKinds.length && tapKinds.length) {
      code = 'auto+tap';
      how = msg('From the host: copied here automatically ({auto}); {tap} with the button in the HUD bar', { auto: kindList(autoKinds), tap: kindList(tapKinds) });
    } else if (autoKinds.length) {
      code = 'auto';
      how = msg('From the host: copied here automatically ({auto})', { auto: kindList(autoKinds) });
    } else {
      code = 'tap';
      how = msg('From the host: when the host copies ({tap}), a button appears in the HUD bar', { tap: kindList(tapKinds) });
    }
    const a = s.available;
    let waiting = 'none', w = msg('Waiting: none');
    if (a && a.secret) { waiting = 'secret'; w = msg('Waiting: not shared (marked as secret)'); }
    else if (a && eff.includes(a.kind)) {
      waiting = a.kind;
      w = a.kind === 'file' ? msg('Waiting: files ({n})', { n: a.items.length }) : msg('Waiting: {what}', { what: what(a.kind) });
    }
    return { code, waiting, message: msg('{how}. {waiting}', { how, waiting: w }) };
  }

  // ---------------- Controller ----------------

  // createController runs the protocol. env:
  //   sendJSON(obj) -> bool, sendBinary(Uint8Array) -> bool    send on the clipboard channel (false when not open)
  //   buffered() -> number, waitLow() -> Promise                 the channel's bufferedAmount and its low-water event
  //   notify(message, level)                                   a notification on screen (level ok / warn / bad)
  //   changed()                                                the state shown in the HUD changed
  //   storage                                                  localStorage (the device restriction)
  //   log(line)                                                self-test lines (kinds and counts only), optional
  //   setTimer(fn, ms) -> handle, clearTimer(handle)          timers (tests use fakes)
  function createController(env) {
    const log = env.log || (() => {});
    const setTimer = env.setTimer || ((f, ms) => setTimeout(f, ms));
    const clearTimer = env.clearTimer || ((h) => clearTimeout(h));
    let server = null;               // the server policy (clip_policy), null until received
    let device = loadDevice(env.storage);
    let open = false;
    let cut = false;                 // the connection is interrupted for now
    let zoomed = false;              // the page is zoomed for now, and sends no input
    let nextId = 1 + Math.floor(Math.random() * (MAX_ID - 1));
    let out = null;                  // client -> host: { id, kind, items, sources, names, state, opts, timer }
    let inb = null;                  // host -> client: { id, kind, state, asm, commit, resolve, timer }
    let avail = null;                // the newest clip_available ({kind, items, secret})

    function newId() {
      const id = nextId;
      nextId = nextId >= MAX_ID ? 1 : nextId + 1;
      return id;
    }

    const eff = () => effective(server, device);

    function sendRestrict() {
      if (!open) return;
      env.sendJSON({ type: 'clip_restrict', to_host: device.to_host, to_client: device.to_client });
      log(`clip restrict to_host=${device.to_host.join(',')} to_client=${device.to_client.join(',')}`);
    }

    function armOut() {
      if (!out) return;
      clearTimer(out.timer);
      const id = out.id;
      out.timer = setTimer(() => { if (out && out.id === id) abortOut('timeout', true); }, STALL_MS);
    }

    function armIn() {
      if (!inb) return;
      clearTimer(inb.timer);
      const id = inb.id;
      inb.timer = setTimer(() => { if (inb && inb.id === id) abortIn('timeout', true); }, STALL_MS);
    }

    // ---- client -> host ----

    function finishOut(ok, reason, names) {
      const t = out;
      if (!t) return;
      out = null;
      clearTimer(t.timer);
      if (ok) {
        const shown = t.kind === 'file' && names && names.length === t.items.length ? names : t.names;
        // after() says false if the page turns out to be zoomed only now
        const noKey = !!t.opts.after && (t.interrupted || t.zoomed || t.opts.after() === false);
        env.notify(noKey ? notices[t.interrupted ? 'sentNoKey' : 'sentZoomed'](t.kind) : notices.sent(t.kind, shown), noKey ? 'warn' : 'ok');
        log(`clip sent kind=${t.kind}${noKey ? ' without the paste key' : ''}`);
      } else {
        env.notify(notices.notSent(t.kind, t.names, reason), 'bad');
        log(`clip not sent kind=${t.kind} reason=${reason}`);
      }
      env.changed();
      if (t.resolve) t.resolve(ok);
    }

    function abortOut(reason, tell) {
      if (!out) return;
      if (tell) env.sendJSON({ type: 'clip_abort', id: out.id, reason: ABORT_REASONS.includes(reason) ? reason : 'error' });
      finishOut(false, reason);
    }

    // send offers content to the host. kind: text / image / file; sources: [{ data: Blob|Uint8Array, name? }].
    // opts.after runs once the host committed it (the paste key). Returns a Promise<boolean>
    function send(kind, sources, opts) {
      opts = opts || {};
      const names = kind === 'file' ? sources.map((s) => s.name) : [];
      const fail = (reason) => {
        env.notify(notices.notSent(kind, names, reason), 'bad');
        log(`clip not sent kind=${kind} reason=${reason}`);
        return Promise.resolve(false);
      };
      if (!open || !server) return fail('disconnected');
      if (!eff().to_host.includes(kind)) return fail('disabled');
      if (out) return fail('busy');
      const items = sources.map((s) => {
        const size = s.data instanceof Uint8Array ? s.data.length : s.data.size;
        return kind === 'file' ? { size, name: s.name } : { size };
      });
      if (items.length === 0 || (kind !== 'file' && items.some((it) => it.size === 0))) {
        env.notify(notices.nothing(), 'warn');
        return Promise.resolve(false);
      }
      if (kind === 'file' && !names.every(validName)) return fail('name');
      if (!validItems(kind, items)) return fail('too_large');
      const r = checkItems(server, kind, items);
      if (r) return fail(r);
      const id = newId();
      return new Promise((resolve) => {
        out = { id, kind, items, sources, names, state: 'offered', opts, timer: 0, resolve, sent: 0, interrupted: cut, zoomed };
        out.total = items.reduce((a, it) => a + it.size, 0);
        armOut();
        env.sendJSON({ type: 'clip_offer', id, kind, items });
        log(`clip offer kind=${kind} items=${items.length}`);
        env.changed();
      });
    }

    async function readRange(src, start, end) {
      if (src instanceof Uint8Array) return src.subarray(start, end);
      return new Uint8Array(await src.slice(start, end).arrayBuffer());
    }

    // Pacing at the policy's rate (bytes per second) with a burst of MAX_BUFFERED: the gateway holds back the channel
    // when a client sends faster, which would also delay the other channels
    const now = env.now || (() => (typeof performance !== 'undefined' ? performance.now() : Date.now()));
    const sleep = env.sleep || ((ms) => new Promise((r) => setTimeout(r, ms)));
    async function pace(t, n) {
      const rate = server ? server.rate : LIMITS.rate[0];
      const allowed = MAX_BUFFERED + (now() - t.started) * rate / 1000;
      if (t.sent + n > allowed) await sleep(Math.ceil((t.sent + n - allowed) * 1000 / rate));
    }

    async function stream(t) {
      t.started = now();
      try {
        for (let i = 0; i < t.sources.length; i++) {
          const src = t.sources[i].data;
          const size = t.items[i].size;
          for (let off = 0; off < size; off += READ_SIZE) {
            const block = await readRange(src, off, Math.min(size, off + READ_SIZE));
            if (out !== t) return;
            if (block.length !== Math.min(READ_SIZE, size - off)) { abortOut('error', true); return; } // the file changed
            for (let o = 0; o < block.length; o += CHUNK) {
              const n = Math.min(CHUNK, block.length - o);
              await pace(t, n);
              if (out !== t) return;
              while (env.buffered() > MAX_BUFFERED - CHUNK) {
                await env.waitLow();
                if (out !== t) return;
              }
              if (!env.sendBinary(encodeChunk(t.id, i, off + o, block.subarray(o, o + CHUNK)))) { abortOut('disconnected', false); return; }
              t.sent += n;
              armOut();
            }
            env.changed();
          }
        }
        if (out !== t) return;
        t.state = 'ended';
        env.sendJSON({ type: 'clip_end', id: t.id });
        armOut();
        env.changed();
      } catch (e) {
        if (out === t) abortOut('error', true); // e.g. the file could not be read
      }
    }

    // ---- host -> client ----

    function finishIn(ok, reason) {
      const t = inb;
      if (!t) return;
      inb = null;
      clearTimer(t.timer);
      if (!ok) {
        if (!t.quiet || reason !== 'empty') env.notify(notices.notReceived(t.kind, reason), 'bad');
        log(`clip not received kind=${t.kind} reason=${reason}`);
      }
      env.changed();
      t.resolve(ok);
    }

    function abortIn(reason, tell) {
      if (!inb) return;
      if (tell) env.sendJSON({ type: 'clip_abort', id: inb.id, reason: ABORT_REASONS.includes(reason) ? reason : 'error' });
      finishIn(false, reason);
    }

    // fetch asks the host for its content of kind. commit(content) is called after the transfer completed and was
    // checked ({ kind, text } / { kind, blob } (PNG) / { kind, files: [{ name, blob }] }); it writes the content to the
    // clipboard or saves it and returns a Promise. clip_done is sent when it resolved; if it throws, the transfer is
    // aborted. opts.quiet: no notice when the host has nothing (automatic copies). Returns a Promise<boolean>
    function fetch(kind, commit, opts) {
      opts = opts || {};
      const fail = (reason) => {
        env.notify(notices.notReceived(kind, reason), 'bad');
        log(`clip not received kind=${kind} reason=${reason}`);
        return Promise.resolve(false);
      };
      if (!open || !server) return fail('disconnected');
      if (!eff().to_client.includes(kind)) return fail('disabled');
      if (inb) return fail('busy');
      const id = newId();
      return new Promise((resolve) => {
        inb = { id, kind, state: 'fetching', asm: null, commit, resolve, timer: 0, quiet: !!opts.quiet,
          unnamed: !!(avail && avail.manual) }; // the names come from a helper that is trusted less: not shown
        armIn();
        env.sendJSON({ type: 'clip_fetch', id, kind });
        log(`clip fetch kind=${kind}`);
        env.changed();
      });
    }

    function onOffer(m) {
      const t = inb;
      if (!t || m.id !== t.id || t.state !== 'fetching') return; // not ours: ignored (the gateway checks ids too)
      if (m.kind !== t.kind) {
        env.sendJSON({ type: 'clip_reject', id: m.id, reason: 'invalid' });
        finishIn(false, 'error');
        return;
      }
      const r = checkItems(server, m.kind, m.items);
      if (r) {
        env.sendJSON({ type: 'clip_reject', id: m.id, reason: r });
        finishIn(false, r);
        return;
      }
      t.state = 'receiving';
      t.items = m.items;
      t.asm = createAssembler(m);
      armIn();
      env.sendJSON({ type: 'clip_accept', id: m.id });
      env.changed();
    }

    function onChunk(c) {
      const t = inb;
      if (!t || c.id !== t.id) return;
      if (t.state !== 'receiving') { abortIn('error', true); return; }
      const r = t.asm.add(c);
      if (r) { abortIn(r, true); return; }
      armIn();
      if (env.progress) env.progress();
    }

    async function onEnd(m) {
      const t = inb;
      if (!t || m.id !== t.id) return;
      if (t.state !== 'receiving' || t.asm.finish()) { abortIn('error', true); return; }
      t.state = 'committing';
      clearTimer(t.timer);
      let content;
      const bytes = (i) => concat(t.asm.parts(i));
      if (t.kind === 'text') {
        const text = decodeText(bytes(0));
        if (text === null) { abortIn('error', true); return; }
        content = { kind: 'text', text };
      } else if (t.kind === 'image') {
        const b = bytes(0);
        if (!isPNG(b) || pngTooBig(b)) { abortIn('error', true); return; }
        content = { kind: 'image', blob: makeBlob([b], 'image/png') };
      } else {
        content = { kind: 'file', files: t.items.map((it, i) => ({ name: it.name, blob: makeBlob(t.asm.parts(i), 'application/octet-stream') })) };
      }
      try {
        await t.commit(content);
      } catch (e) {
        if (inb === t) {
          env.sendJSON({ type: 'clip_abort', id: t.id, reason: 'error' });
          finishIn(false, 'write');
        }
        return;
      }
      if (inb !== t) return;
      env.sendJSON({ type: 'clip_done', id: t.id });
      inb = null;
      env.notify(t.kind !== 'file' ? notices.copied(t.kind) : t.unnamed ? notices.downloadedN(content.files.length)
        : notices.downloaded(content.files.map((f) => f.name)), 'ok');
      log(`clip received kind=${t.kind} items=${t.items.length}`);
      env.changed();
      t.resolve(true);
    }

    function makeBlob(parts, type) {
      return typeof Blob !== 'undefined' ? new Blob(parts, { type }) : { parts, type, size: parts.reduce((a, p) => a + p.length, 0) };
    }

    // ---- messages ----

    function onMessage(data) {
      if (typeof data !== 'string') {
        const c = parseChunk(data);
        if (!c) { if (inb && inb.state === 'receiving') abortIn('error', true); return; }
        onChunk(c);
        return;
      }
      const m = parseControl(data);
      if (!m) { log('clip invalid message'); return; }
      if (m.type !== 'clip_policy' && m.type !== 'clip_available') log(`clip recv ${m.type}${m.reason ? ' reason=' + m.reason : ''}`);
      switch (m.type) {
        case 'clip_policy':
          server = { ...m.policy, to_host: canonical(m.policy.to_host), to_client: canonical(m.policy.to_client) };
          log(`clip policy to_host=${server.to_host.join(',')} to_client=${server.to_client.join(',')}`);
          env.changed();
          break;
        case 'clip_accept':
          if (out && m.id === out.id && out.state === 'offered') {
            out.state = 'sending';
            armOut();
            env.changed();
            stream(out);
          }
          break;
        case 'clip_reject':
          if (out && m.id === out.id && out.state === 'offered') finishOut(false, m.reason);
          else if (inb && m.id === inb.id && inb.state === 'fetching') finishIn(false, m.reason);
          break;
        case 'clip_done':
          if (out && m.id === out.id && out.state === 'ended') finishOut(true, '', m.names);
          break;
        case 'clip_abort':
          if (out && m.id === out.id) finishOut(false, m.reason);
          else if (inb && m.id === inb.id) finishIn(false, m.reason);
          break;
        case 'clip_offer':
          onOffer(m);
          break;
        case 'clip_end':
          onEnd(m);
          break;
        case 'clip_available':
          avail = m.secret ? { kind: '', items: [], secret: true } : { kind: m.kind || '', items: m.items || [], secret: false, manual: m.manual === true };
          log(`clip available kind=${avail.kind || 'none'} items=${avail.items.length} secret=${avail.secret}`);
          if (env.available) env.available(avail);
          env.changed();
          break;
        default:
          // clip_fetch is never sent to the client
      }
    }

    function onOpen() {
      open = true;
      sendRestrict();
      env.changed();
    }

    function onClose() {
      open = cut = false;
      if (out) finishOut(false, 'disconnected');
      if (inb) finishIn(false, 'disconnected');
      server = null;
      avail = null;
      env.changed();
    }

    // interrupted: the connection stopped for now (on), or is back. What is sent meanwhile may still arrive, but the
    // paste key is left to the user then: like other input, it must not reach the host long after it was meant
    function interrupted(on) {
      cut = on;
      if (on && out) out.interrupted = true;
    }
    // held: the same while the page sends no input because it is zoomed
    function held(on) {
      zoomed = on;
      if (on && out) out.zoomed = true;
    }

    // setDevice turns a kind on or off for this device and tells the gateway. A kind the server disabled cannot be
    // turned on (it stays off in the effective policy either way)
    function setDevice(dir, kind, on) {
      if (!DIRS.includes(dir) || !KINDS.includes(kind)) return false;
      const l = device[dir].filter((k) => k !== kind);
      if (on) l.push(kind);
      device = { ...device, [dir]: canonical(l) };
      saveDevice(env.storage, device);
      sendRestrict();
      env.changed();
      return true;
    }

    return {
      onOpen, onClose, onMessage, send, fetch, setDevice, interrupted, held,
      cancel() { abortOut('canceled', true); abortIn('canceled', true); },
      server: () => server,
      device: () => device,
      effective: eff,
      available: () => avail,
      clearAvailable() { avail = null; env.changed(); },
      busy: () => ({ out: !!out, in: !!inb }),
      progress: () => ({
        out: out && out.state !== 'offered' ? (out.total ? out.sent / out.total : 1) : null,
        in: inb && inb.asm ? inb.asm.progress() : null,
      }),
      isOpen: () => open,
    };
  }

  // ---------------- Browser glue ----------------

  // pasteContent picks what a paste event (or a drop) carries: files, else one image, else text.
  // A single image file is treated as an image (browsers put a copied picture there as "image.png"). Returns
  // { kind, sources } or null. dt is a DataTransfer
  function pasteContent(dt) {
    if (!dt) return null;
    const files = Array.from(dt.files || []);
    if (files.length === 1 && /^image\//.test(files[0].type)) return { kind: 'image', sources: [{ data: files[0] }] };
    if (files.length) return { kind: 'file', sources: files.map((f) => ({ data: f, name: f.name })) };
    const text = typeof dt.getData === 'function' ? dt.getData('text/plain') : '';
    if (text) return { kind: 'text', sources: [{ data: new TextEncoder().encode(text) }] };
    return null;
  }

  // toPNG returns a PNG blob of an image blob (converted with a canvas when it is another type)
  async function toPNG(blob) {
    if (blob.type === 'image/png') return blob;
    const bmp = await createImageBitmap(blob);
    let canvas;
    if (typeof OffscreenCanvas !== 'undefined') canvas = new OffscreenCanvas(bmp.width, bmp.height);
    else { canvas = document.createElement('canvas'); canvas.width = bmp.width; canvas.height = bmp.height; }
    canvas.getContext('2d').drawImage(bmp, 0, 0);
    if (bmp.close) bmp.close();
    if (canvas.convertToBlob) return canvas.convertToBlob({ type: 'image/png' });
    return new Promise((resolve, reject) => canvas.toBlob((b) => (b ? resolve(b) : reject(new Error('toBlob'))), 'image/png'));
  }

  // autoCopySupported: whether host content can be written to this device's clipboard without a tap (Chromium-based
  // browsers while the page has focus). Safari (every browser on iPhone and iPad) and Firefox need a tap: they get the
  // "Copy to this device" button instead
  function autoCopySupported(nav) {
    if (!nav || !nav.clipboard || typeof nav.clipboard.write !== 'function') return false;
    if (/iPhone|iPad|iPod/.test(nav.userAgent || '') || (nav.platform === 'MacIntel' && nav.maxTouchPoints > 1)) return false;
    return !!nav.userAgentData; // Chromium only
  }

  // ---------------- Reading this device's clipboard: what to press, and trying again (2026-12-24) ----------------
  // Browsers ask before a page may read the clipboard: Safari and Firefox with a small "Paste" bubble next to the tap,
  // Chromium with a question of its own. The page says what to press while the browser waits, and offers "Try again"
  // when the read failed. Why it failed is not known (pressing beside the bubble looks the same as a refusal)

  const ASK_DELAY_MS = 300;    // a read that needs no question is over by then, so nothing flickers
  const ASK_REFUSED_MS = 30000; // how long the message with "Try again" stays
  const ASK_RELEASE_MS = 700;  // the click comes right after the finger is lifted, or not at all

  // askFamily: how this browser asks. Every browser on iPhone and iPad is WebKit
  function askFamily(n) {
    if (n && n.userAgentData) return 'chromium';
    if (n && /\bFirefox\//.test(n.userAgent || '')) return 'firefox';
    return 'webkit';
  }

  // askMessage: the text for a state of createAsk. b: { family, touch, mac }
  function askMessage(state, b) {
    if (state === 'waiting') {
      if (b.family === 'chromium') return msg('Choose "Allow" in the browser\'s question about the clipboard');
      if (b.family === 'firefox') return msg('Press "Paste" in the small menu next to the button');
      return msg('Press "Paste" in the bubble');
    }
    if (state === 'blocked') return msg('The browser blocks reading the clipboard on this site. Allow "Clipboard" in the site settings (the icon at the left of the address), then try again');
    if (state === 'again') {
      if (b.touch) return msg('The clipboard could not be read again. Another way: touch and hold the box below, and choose "Paste"');
      return msg('The clipboard could not be read again. Another way: click the remote screen and press {key}', { key: b.mac ? '⌘V' : 'Ctrl+V' });
    }
    if (b.family === 'chromium') return msg('The clipboard could not be read. Try again, and choose "Allow" if the browser asks');
    if (b.family === 'firefox') return msg('The clipboard could not be read. Try again, then press "Paste" in the small menu');
    return msg('The clipboard could not be read. Try again, then press "Paste"');
  }

  // askBox: whether the box to paste into is shown. The browser asks nothing when someone pastes there, and it takes
  // pictures too. Only for touch: with a keyboard, the paste key on the remote screen is shorter
  function askBox(state, touch) { return touch && (state === 'again' || state === 'blocked'); }

  // createAsk follows the reads. env:
  //   read() -> promise of the content (called at once, inside the click: a later call would be refused),
  //   permission() -> promise of 'granted', 'denied', 'prompt' or '' (not known),
  //   hint(on): what to press, panel(state): the message with "Try again" ('refused', 'again', 'blocked'; '' hides it),
  //   freezes: the page stops inside read() while the browser asks (WebKit waits for the answer there). Nothing can be
  //     drawn then, so the hint is shown when the button is touched (press), before the click starts the read
  //   setTimer(f, ms), clearTimer(h)
  // run() returns the content, null when the clipboard is empty, or undefined when there is nothing to send
  function createAsk(env) {
    let seq = 0;      // the newest read
    let settled = 0;  // reads up to this one are over (one of them brought the content)
    let refusals = 0; // in a row
    let hinted = false;
    let state = '';
    let hintTimer = null, panelTimer = null;

    function setHint(on) {
      if (hintTimer !== null) { env.clearTimer(hintTimer); hintTimer = null; }
      if (on !== hinted) { hinted = on; env.hint(on); }
    }
    function setPanel(s) {
      if (panelTimer !== null) { env.clearTimer(panelTimer); panelTimer = null; }
      if (s !== state) { state = s; env.panel(s); }
      if (s) panelTimer = env.setTimer(() => { panelTimer = null; close(); }, ASK_REFUSED_MS);
    }
    function close() { refusals = 0; setPanel(''); }
    const hintLater =(on, ms) => { hintTimer = env.setTimer(() => { hintTimer = null; setHint(on); }, ms); };

    async function run() {
      const my = ++seq;
      setHint(!!env.freezes);
      let reading;
      try { reading = Promise.resolve(env.read()); } catch (e) { reading = Promise.reject(e); }
      setPanel('');
      if (!env.freezes) {
        hintLater(true, ASK_DELAY_MS);
        // Allowed for good: a slow read (a large picture) is not a question
        env.permission().then((p) => { if (p === 'granted' && my === seq) setHint(false); });
      }
      let content;
      try {
        content = await reading;
      } catch (_) {
        // A second tap can end the first read; only the newest one says so
        if (my !== seq || my <= settled) return undefined;
        setHint(false);
        refusals++;
        const p = await env.permission();
        if (my !== seq || my <= settled) return undefined;
        setPanel(p === 'denied' ? 'blocked' : refusals > 1 ? 'again' : 'refused');
        return undefined;
      }
      if (my <= settled) return undefined; // already sent by another tap
      settled = seq;
      refusals = 0;
      setHint(false);
      setPanel('');
      return content;
    }

    return {
      run,
      press() { if (env.freezes) setHint(true); },
      release() { if (env.freezes && hinted) { setHint(true); hintLater(false, ASK_RELEASE_MS); } }, // no click follows a long press
      cancel() { if (env.freezes) setHint(false); },
      close,
      stay() { if (state) setPanel(state); }, // the box is being used: the time starts again
      reset() { setHint(false); close(); },
    };
  }

  // askPlace: where the message goes. size { w, h }; area (the visible part) and avoid (the HUD, keyboards, notices) are
  // { l, t, r, b }; point { x, y } is where the finger was. With asking, it first of all stays clear of the bubble,
  // which the browser draws around that point and over the page; then of avoid; then it is near the point. Returns
  // { left, top }
  const BUBBLE_X = 140, BUBBLE_Y = 90, ASK_GAP = 8;
  function askPlace(size, area, point, avoid, asking) {
    const over = (x, y, o) => Math.max(0, Math.min(x + size.w, o.r) - Math.max(x, o.l)) * Math.max(0, Math.min(y + size.h, o.b) - Math.max(y, o.t));
    const bubble = { l: point.x - BUBBLE_X, r: point.x + BUBBLE_X, t: point.y - BUBBLE_Y, b: point.y + BUBBLE_Y };
    const minX = area.l + ASK_GAP, maxX = Math.max(minX, area.r - ASK_GAP - size.w);
    const minY = area.t + ASK_GAP, maxY = Math.max(minY, area.b - ASK_GAP - size.h);
    let best = null;
    for (const x of [(minX + maxX) / 2, minX, maxX]) {
      for (let y = minY; ; y = Math.min(y + 8, maxY)) {
        const cost = [asking ? over(x, y, bubble) : 0, avoid.reduce((a, o) => a + over(x, y, o), 0),
          Math.hypot(x + size.w / 2 - point.x, y + size.h / 2 - point.y)];
        const d = best ? cost.findIndex((c, i) => c !== best.cost[i]) : 0;
        if (!best || (d >= 0 && cost[d] < best.cost[d])) best = { cost, left: x, top: y };
        if (y >= maxY) break;
      }
    }
    return { left: Math.round(best.left), top: Math.round(best.top) };
  }

  // createBrowser wires a controller to the page. opts:
  //   I (Y2I18n), dom ({ bar, avail, copy, download, row, send, files, fileInput, status, state, device, askHint,
  //   ask, askText, askBox, askRetry, askClose }), video, placeAsk(el, point) (puts askHint or ask away from the point pressed),
  //   isInputTarget(target) -> bool (where a paste goes to the host), pasteKey() (sends the paste key combination),
  //   notify(message, level), log(line), storage, noteError(where, e),
  //   scene() -> the secure input scene, typeText(text) (a text paste in a secure input scene is typed instead)
  function createBrowser(opts) {
    const I = opts.I;
    const dom = opts.dom;
    const nav = typeof navigator !== 'undefined' ? navigator : null;
    const auto = autoCopySupported(nav);
    let byTap = false;      // the gateway wants a tap for every copy (what is announced then says "manual" too)
    let pendingAuto = null; // newest announcement waiting for the page to get the focus back (automatic copies)
    let lowWaiters = [];
    let current = null;     // the clipboard DataChannel of the current connection

    const ctrl = createController({
      sendJSON(o) {
        const c = current;
        if (!c || c.readyState !== 'open') return false;
        c.send(JSON.stringify(o));
        return true;
      },
      sendBinary(b) {
        const c = current;
        if (!c || c.readyState !== 'open') return false;
        c.send(b);
        return true;
      },
      buffered() { return current ? current.bufferedAmount : 0; },
      waitLow() {
        return new Promise((resolve) => {
          const c = current;
          if (!c || c.readyState !== 'open' || c.bufferedAmount <= LOW_WATER) { resolve(); return; }
          lowWaiters.push(resolve);
        });
      },
      notify: opts.notify,
      changed: render,
      progress: renderSoon,
      available: onAvailable,
      storage: opts.storage,
      log: opts.log,
    });

    // attach is called with each new clipboard channel, detach when the connection is torn down. Events of an old
    // channel (closing after a new connection started) are ignored
    function wakeWaiters() { const w = lowWaiters; lowWaiters = []; w.forEach((f) => f()); }
    function attach(c) {
      detach();
      current = c;
      c.binaryType = 'arraybuffer';
      c.bufferedAmountLowThreshold = LOW_WATER;
      c.addEventListener('bufferedamountlow', () => { if (c === current) wakeWaiters(); });
      c.addEventListener('open', () => { if (c === current) ctrl.onOpen(); });
      c.addEventListener('close', () => { if (c === current) detach(); });
      c.addEventListener('message', (ev) => {
        if (c !== current) return;
        try { ctrl.onMessage(ev.data); } catch (e) { opts.noteError('clipboard', e); }
      });
    }
    function detach() {
      if (!current) return;
      current = null;
      pendingAuto = null;
      wakeWaiters();
      ask.reset();
      ctrl.onClose();
    }

    // ---- client -> host ----

    async function sendContent(c, after) {
      if (!c) { opts.notify(notices.nothing(), 'warn'); return false; }
      if (c.kind === 'image') {
        try {
          c = { kind: 'image', sources: [{ data: await toPNG(c.sources[0].data) }] };
        } catch (e) {
          opts.notify(notices.notSent('image', null, 'error'), 'bad');
          return false;
        }
      }
      return ctrl.send(c.kind, c.sources, { after });
    }

    // The paste event while the remote screen has the focus (Ctrl+V / Cmd+V on a PC): send the content, then the paste
    // key so that the host application pastes it. Before the gateway has sent a policy (an older gateway) the paste is
    // left to the existing text path (beforeinput insertFromPaste)
    // In a secure input scene (lock screen, password field) the clipboard is not used: pasted text is typed instead
    // (the helper turns it into keystrokes), anything else is not sent
    function onPaste(ev) {
      if (!opts.isInputTarget(ev.target) || !ctrl.server()) return;
      ev.preventDefault();
      ev.stopPropagation();
      // onPaste may return the paste key for this paste (Ctrl+Shift+V: the terminals' key); otherwise the default
      const key = (opts.onPaste && opts.onPaste()) || opts.pasteKey;
      const c = pasteContent(ev.clipboardData);
      const scene = opts.scene ? opts.scene() : 'normal';
      if (scene && scene !== 'normal') {
        if (c && c.kind === 'text' && ctrl.effective().to_host.includes('text')) opts.typeText(new TextDecoder().decode(c.sources[0].data));
        else if (c) opts.notify(notices.notSent(c.kind, c.kind === 'file' ? c.sources.map((s) => s.name) : null, c.kind === 'text' ? 'disabled' : 'locked'), 'bad');
        return;
      }
      sendContent(c, c ? key : null).catch((e) => opts.noteError('clipboard', e));
    }
    document.addEventListener('paste', onPaste, true);

    // Files dropped on the remote screen (no paste key afterwards)
    function onDragOver(ev) {
      if (!ctrl.server() || !ev.dataTransfer || !Array.from(ev.dataTransfer.types || []).includes('Files')) return;
      ev.preventDefault();
      ev.dataTransfer.dropEffect = ctrl.effective().to_host.includes('file') ? 'copy' : 'none';
    }
    function onDrop(ev) {
      if (!ctrl.server()) return;
      const files = ev.dataTransfer ? Array.from(ev.dataTransfer.files || []) : [];
      if (!files.length) return;
      ev.preventDefault();
      ctrl.send('file', files.map((f) => ({ data: f, name: f.name }))).catch((e) => opts.noteError('clipboard', e));
    }
    for (const el of [opts.video, document.body]) {
      el.addEventListener('dragover', onDragOver);
      el.addEventListener('drop', onDrop);
    }

    // The file picker button
    dom.files.addEventListener('click', (ev) => {
      ev.stopPropagation();
      dom.files.blur();
      dom.fileInput.value = '';
      dom.fileInput.click();
    });
    dom.fileInput.addEventListener('change', () => {
      const files = Array.from(dom.fileInput.files || []);
      dom.fileInput.value = '';
      if (files.length) ctrl.send('file', files.map((f) => ({ data: f, name: f.name }))).catch((e) => opts.noteError('clipboard', e));
    });

    // Reads the device's clipboard. Returns the content or null when it is empty; fails when the browser refuses
    async function readDevice() {
      if (nav.clipboard && typeof nav.clipboard.read === 'function') {
        const items = await nav.clipboard.read();
        for (const it of items) {
          const img = it.types.find((t) => /^image\//.test(t));
          if (img) return { kind: 'image', sources: [{ data: await it.getType(img) }] };
        }
        for (const it of items) {
          if (!it.types.includes('text/plain')) continue;
          const text = await (await it.getType('text/plain')).text();
          return text ? { kind: 'text', sources: [{ data: new TextEncoder().encode(text) }] } : null;
        }
      } else if (nav.clipboard && typeof nav.clipboard.readText === 'function') {
        const text = await nav.clipboard.readText();
        if (text) return { kind: 'text', sources: [{ data: new TextEncoder().encode(text) }] };
      }
      return null;
    }

    let askPoint = { x: 0, y: 0 }; // where the button was pressed
    let askAction = null;          // what "Try again" repeats: sends the content that was read
    const askShow = (el, text, state) => {
      el.hidden = !state;
      const touch = typeof matchMedia === 'function' && matchMedia('(pointer: coarse)').matches;
      if (el === dom.ask) {
        dom.askBox.hidden = !askBox(state, touch);
        dom.askBox.textContent = ''; // (what an input method composed there cannot be prevented)
      }
      if (state) {
        I.setText(text, askMessage(state, {
          family: askFamily(nav),
          touch,
          mac: /^Mac/.test(nav.platform || ''),
        }));
        opts.placeAsk(el, askPoint);
      }
    };
    const ask = createAsk({
      read: readDevice,
      async permission() {
        try { return (await nav.permissions.query({ name: 'clipboard-read' })).state; } catch (_) { return ''; }
      },
      hint(on) { askShow(dom.askHint, dom.askHint, on ? 'waiting' : ''); opts.log('clip hint ' + (on ? 'shown' : 'hidden')); },
      panel(state) { askShow(dom.ask, dom.askText, state); opts.log('clip ask ' + (state || 'hidden')); },
      get freezes() { return askFamily(nav) === 'webkit'; },
      setTimer: (f, ms) => setTimeout(f, ms),
      clearTimer: (h) => clearTimeout(h),
    });

    // A button that reads the clipboard inside its click and sends it with action (null: as the last time)
    function reads(el, action) {
      el.addEventListener('pointerdown', (ev) => {
        ev.stopPropagation();
        if (!ev.isPrimary || ev.button !== 0) return;
        askPoint = { x: ev.clientX, y: ev.clientY };
        ask.press();
      });
      el.addEventListener('pointerup', () => ask.release());
      for (const t of ['pointercancel', 'pointerleave']) {
        // Lifting a finger also leaves the button, right after pointerup
        el.addEventListener(t, (ev) => { if (t === 'pointercancel' || ev.buttons) ask.cancel(); });
      }
      el.addEventListener('click', (ev) => {
        ev.stopPropagation();
        if (ev.detail === 0) { // pressed with a key: no position
          const r = el.getBoundingClientRect();
          askPoint = { x: (r.left + r.right) / 2, y: (r.top + r.bottom) / 2 };
        }
        if (action) askAction = action;
        const act = askAction;
        ask.run().then((c) => (c === undefined ? undefined : sendContent(c, act(c)))).catch((e) => opts.noteError('clipboard', e));
        el.blur();
      });
    }
    reads(dom.askRetry, null);
    // The box takes a paste and nothing else; what is pasted never gets into the page
    dom.askBox.addEventListener('beforeinput', (ev) => ev.preventDefault());
    dom.askBox.addEventListener('drop', (ev) => ev.preventDefault());
    for (const t of ['pointerdown', 'focus']) dom.askBox.addEventListener(t, () => ask.stay());
    dom.askBox.addEventListener('paste', (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      const c = pasteContent(ev.clipboardData);
      const act = askAction;
      if (c) { dom.askBox.blur(); ask.close(); }
      if (act) sendContent(c, act(c)).catch((e) => opts.noteError('clipboard', e));
    });
    dom.askClose.addEventListener('click', (ev) => { ev.stopPropagation(); dom.askClose.blur(); ask.close(); });

    // "Send clipboard to host": the content only (the host application is not told to paste)
    reads(dom.send, () => null);

    // "Paste into terminal": sends the text, then the terminals' paste key (Ctrl+Shift+V) to the host. For devices
    // without that key (the iPhone): the default paste sends Ctrl+V, which a Linux terminal does not paste with
    if (dom.sendTerm) reads(dom.sendTerm, (c) => (c && c.kind === 'text' ? opts.pasteKeyTerminal : null));

    // ---- host -> client ----

    async function writeAuto(content) {
      if (content.kind === 'text') await nav.clipboard.writeText(content.text);
      else await nav.clipboard.write([new ClipboardItem({ 'image/png': content.blob })]);
    }

    // Automatic copy (Chromium while the page has focus). If it fails (e.g. the browser refused the write), the
    // "Copy to this device" button is shown for that content instead
    function fetchAuto(a) {
      ctrl.fetch(a.kind, writeAuto, { quiet: true }).then((ok) => {
        if (ctrl.available() !== a) return;
        if (ok) ctrl.clearAvailable();
        else { a.manual = true; render(); }
      });
    }

    function onAvailable(a) {
      pendingAuto = null;
      if (a.secret) { opts.notify(notices.secret(), 'warn'); return; }
      if (!auto || a.manual || (a.kind !== 'text' && a.kind !== 'image') || !ctrl.effective().to_client.includes(a.kind)) return;
      if (document.hasFocus() && document.visibilityState === 'visible' && !ctrl.busy().in) fetchAuto(a);
      else pendingAuto = a; // only the newest is kept
    }
    window.addEventListener('focus', () => {
      const a = pendingAuto;
      pendingAuto = null;
      if (a && a === ctrl.available() && !ctrl.busy().in) fetchAuto(a);
    });

    // "Copy to this device": the content is fetched after the tap; ClipboardItem with a promise keeps the user
    // activation (Safari). Browsers without promise support in ClipboardItem write after the fetch
    dom.copy.addEventListener('click', (ev) => {
      ev.stopPropagation();
      dom.copy.blur();
      const a = ctrl.available();
      if (!a || (a.kind !== 'text' && a.kind !== 'image')) return;
      const mime = a.kind === 'text' ? 'text/plain' : 'image/png';
      let give, fail;
      const blobP = new Promise((res, rej) => { give = res; fail = rej; });
      blobP.catch(() => {}); // a failed fetch is notified by the controller
      let writeP = null;
      if (typeof ClipboardItem !== 'undefined' && nav.clipboard && typeof nav.clipboard.write === 'function') {
        try {
          writeP = nav.clipboard.write([new ClipboardItem({ [mime]: blobP })]);
        } catch (_) { writeP = null; }
      }
      if (writeP) writeP.catch(() => {}); // the result is awaited in commit
      ctrl.fetch(a.kind, async (content) => {
        const blob = content.kind === 'text' ? new Blob([content.text], { type: 'text/plain' }) : content.blob;
        if (writeP) { give(blob); await writeP; return; }
        if (content.kind === 'text') await nav.clipboard.writeText(content.text);
        else await nav.clipboard.write([new ClipboardItem({ 'image/png': blob })]);
      }).then((ok) => {
        if (!ok) fail(new Error('not received'));
        else if (ctrl.available() === a) ctrl.clearAvailable();
      });
    });

    // "Download": the files are fetched after the tap and saved as browser downloads (never automatically)
    dom.download.addEventListener('click', (ev) => {
      ev.stopPropagation();
      dom.download.blur();
      const a = ctrl.available();
      if (!a || a.kind !== 'file') return;
      ctrl.fetch('file', async (content) => {
        for (const f of content.files) {
          const url = URL.createObjectURL(f.blob);
          const link = document.createElement('a');
          link.href = url;
          link.download = downloadName(f.name);
          link.rel = 'noopener';
          link.hidden = true;
          document.body.appendChild(link);
          link.click();
          link.remove();
          setTimeout(() => URL.revokeObjectURL(url), 60000);
        }
      }).then((ok) => { if (ok && ctrl.available() === a) ctrl.clearAvailable(); });
    });

    // ---- the HUD ----

    // The device settings: one checkbox per direction and kind. Kinds the server disabled are shown as such and cannot
    // be turned on
    const KIND_LABEL = { text: msg('Text'), image: msg('Image'), file: msg('Files') };
    const DIR_LABEL = { to_host: msg('To host'), to_client: msg('To this device') };
    const boxes = {};
    for (const dir of DIRS) {
      const line = document.createElement('div');
      line.className = 'clip-dir';
      const name = document.createElement('span');
      name.className = 'clip-dirname';
      I.setText(name, DIR_LABEL[dir]);
      line.appendChild(name);
      for (const kind of KINDS) {
        const label = document.createElement('label');
        const box = document.createElement('input');
        box.type = 'checkbox';
        box.dataset.dir = dir;
        box.dataset.kind = kind;
        const text = document.createElement('span');
        I.setText(text, KIND_LABEL[kind]);
        const off = document.createElement('span');
        off.className = 'clip-off';
        I.setText(off, msg('(disabled by the server)'));
        label.append(box, ' ', text, off);
        line.append(label, ' ');
        box.addEventListener('change', () => {
          box.blur();
          ctrl.setDevice(dir, kind, box.checked);
        });
        boxes[dir + '.' + kind] = { box, off };
      }
      dom.device.appendChild(line);
    }

    let renderQueued = false;
    function renderSoon() {
      if (renderQueued) return;
      renderQueued = true;
      setTimeout(() => { renderQueued = false; render(); }, 200);
    }

    function render() {
      const server = ctrl.server();
      dom.row.hidden = !server;
      const eff = ctrl.effective();
      const dev = ctrl.device();
      for (const dir of DIRS) {
        for (const kind of KINDS) {
          const b = boxes[dir + '.' + kind];
          const byServer = !!server && server[dir].includes(kind);
          b.box.disabled = !byServer;
          b.box.checked = byServer && dev[dir].includes(kind);
          b.off.hidden = !server || byServer;
        }
      }
      dom.send.disabled = !eff.to_host.includes('text') && !eff.to_host.includes('image');
      if (dom.sendTerm) dom.sendTerm.disabled = !eff.to_host.includes('text');
      dom.files.disabled = !eff.to_host.includes('file');
      const busy = ctrl.busy();
      const p = ctrl.progress();
      if (p.out !== null) I.setText(dom.status, notices.sending(p.out));
      else if (p.in !== null) I.setText(dom.status, notices.receiving(p.in));
      else I.setText(dom.status, '');
      // The bar: what the host clipboard has, with the button that copies or downloads it after a tap
      const a = ctrl.available();
      let show = false;
      dom.copy.hidden = dom.download.hidden = true;
      if (a && a.secret) {
        I.setText(dom.avail, notices.secret());
        show = true;
      } else if (a && a.kind && eff.to_client.includes(a.kind) && (a.kind === 'file' || !auto || a.manual)) {
        I.setText(dom.avail, notices.available(a));
        if (a.kind === 'file') dom.download.hidden = false; else dom.copy.hidden = false;
        dom.copy.disabled = dom.download.disabled = busy.in;
        show = true;
      }
      if (!show) I.setText(dom.avail, '');
      dom.bar.hidden = !show;
      // The line in the clipboard row: what happens with copies made on the host (kinds and counts only)
      if (dom.state) {
        const st = hostState({ server, device: dev, scene: opts.scene ? opts.scene() : 'normal', auto: auto && !byTap, available: a });
        I.setText(dom.state, st ? st.message : '');
        dom.state.dataset.state = st ? st.code : '';
        dom.state.dataset.waiting = st ? st.waiting : '';
        dom.state.className = 'clip-state' + (st && st.code !== 'auto' && st.code !== 'auto+tap' && st.code !== 'tap' ? ' off' : '');
      }
    }

    function setByTap(on) {
      if (byTap === on) return;
      byTap = on;
      render();
    }

    render();
    return { ctrl, attach, detach, render, auto, setByTap, interrupted: ctrl.interrupted, held: ctrl.held };
  }

  const api = {
    KINDS, CHUNK, HEADER, MAX_BUFFERED, LOW_WATER, STALL_MS, DEVICE_KEY, LIMITS,
    validName, validPolicy, parseControl, encodeChunk, parseChunk, effective, checkItems, loadDevice, saveDevice,
    createAssembler, isPNG, decodeText, downloadName, notices, hostState, pasteContent, autoCopySupported, createController,
    ASK_DELAY_MS, ASK_REFUSED_MS, BUBBLE_X, BUBBLE_Y, askFamily, askMessage, askBox, createAsk, askPlace, createBrowser,
  };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Clipboard = api;
})(typeof window !== 'undefined' ? window : globalThis);
