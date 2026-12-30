// Practice (/practice, docs/SETTINGS.md "Practice"): the page as it is, with a computer that exists only in this file. The
// gateway serves index.html with this script before app.js; it takes the place of the WebSocket and of WebRTC, so nothing
// reaches the host, and the connection of another device stays as it is. app.js only checks that this script ran to its
// end, or else it stops instead of connecting to the host. Fingers, keyboards and settings work the way they do with a
// computer, because it is the same code.
//
// The computer is drawn into a canvas, whose stream is the video. It shows one exercise at a time (STEPS) and only
// knows what a helper would get: positions, buttons, the wheel, keys and text.
//
// Without a gateway (a copy of the page in an app), it works too: what /api/session would say is made up here.
//
// Loaded with <script> it starts by itself; required from Node it sets module.exports (unit tests).
(function (root) {
  'use strict';
  const node = typeof module !== 'undefined' && module.exports;
  const I = node ? require('./i18n.js') : root.Y2I18n;
  const { SYMBOLS } = node ? require('./keychars.js') : root.Y2KeyChars;
  const t = I.t;

  const W = 1280, H = 720;
  const LEFT = 1, RIGHT = 2;
  const DOUBLE_MS = 600, DOUBLE_PX = 40; // two clicks within this are a double click (as GNOME has it, a little looser)
  const LINES = 40, LINE_H = 60;
  const LIST = { x: 340, y: 190, w: 600, h: 440 };
  const FIELD = { x: 240, y: 340, w: 800, h: 100 };
  const FOLDER = { x: 540, y: 290, w: 200, h: 200 };
  const FRAME = { x: 860, y: 270, w: 260, h: 260 };
  const BOX = { x: 180, y: 320, w: 160, h: 160 };
  const TARGET = { x: 440, y: 320, w: 400, h: 140 };
  const SKIP = { x: 1000, y: 20, w: 120, h: 72 };
  const LEAVE = { x: 1136, y: 20, w: 124, h: 72 };
  const AGAIN = { x: 240, y: 380, w: 340, h: 110 };
  const CONNECT = { x: 640, y: 380, w: 400, h: 110 };
  const MENU = { w: 320, h: 180 };
  const TILE = 34, TILES = [3, 8, 5, 9, 2, 6], TILE_WANTED = 9;
  const tileAt = (i) => ({ x: 520 + (i % 3) * 84, y: 330 + Math.floor(i / 3) * 70, w: TILE, h: TILE });

  const inside = (r, x, y) => x >= r.x && y >= r.y && x < r.x + r.w && y < r.y + r.h;

  // The exercises: what to do with fingers, and with a mouse
  const STEPS = [
    { id: 'click', touch: () => t('Tap the button'), mouse: () => t('Click the button') },
    { id: 'double', touch: () => t('Tap the folder twice, quickly'), mouse: () => t('Double-click the folder') },
    { id: 'right', touch: () => t('Hold your finger on the folder, then lift it, for a right click'), mouse: () => t('Right-click the folder') },
    { id: 'drag', touch: () => t('Drag the box into the frame with one finger'), mouse: () => t('Drag the box into the frame') },
    { id: 'scroll', touch: () => t('Scroll to the end with two fingers'), mouse: () => t('Scroll to the end') },
    { id: 'zoom', touch: () => t('Spread two fingers to zoom in, then tap the 9'), mouse: () => t('Click the 9') },
    { id: 'type', touch: () => t('Tap the field, open the keyboard, type a word and press Enter'), mouse: () => t('Click the field, type a word and press Enter') },
  ];

  // charOf: what a key of the host's keyboard types ('' if nothing)
  function charOf(code, shift, layout) {
    let m = /^Key([A-Z])$/.exec(code);
    if (m) return shift ? m[1] : m[1].toLowerCase();
    m = /^(Digit|Numpad)([0-9])$/.exec(code);
    if (m && (m[1] === 'Numpad' || !shift)) return m[2];
    for (const [c, [k, s]] of Object.entries(SYMBOLS[layout] || SYMBOLS.us)) if (k === code && s === shift) return c;
    return '';
  }

  // createWorld is the computer without its picture. input(m) and motion(m) take what the page sends. opts:
  // layout() of its keyboard, touch (which words to use), now(), leave() (to the real computer), refused() (text
  // without a field)
  function createWorld(opts) {
    const now = opts.now || (() => performance.now());
    const s = { step: 0, x: W / 2, y: H / 2, b: 0, box: null, held: null, scroll: 0, menu: null, focus: false, text: '', click: null, wrong: false };
    const mods = new Set();
    let last = null; // the click before (a double click)
    const id = () => (s.step < STEPS.length ? STEPS[s.step].id : 'end');
    const go = (n) => {
      Object.assign(s, { step: n, box: { x: BOX.x, y: BOX.y }, held: null, scroll: 0, menu: null, focus: false, text: '', wrong: false });
      last = null;
    };
    const next = () => go(Math.min(STEPS.length, s.step + 1));
    go(0);

    function down(x, y, right) {
      s.click = { x, y, at: now() };
      if (right) {
        if (id() === 'right' && inside(FOLDER, x, y)) s.menu = { x: Math.min(x, W - MENU.w), y: Math.min(y, H - MENU.h) };
        return;
      }
      if (inside(LEAVE, x, y)) { opts.leave(); return; }
      if (s.step < STEPS.length && inside(SKIP, x, y)) { next(); return; }
      const twice = last && now() - last.at <= DOUBLE_MS && Math.hypot(x - last.x, y - last.y) <= DOUBLE_PX;
      last = { x, y, at: now() };
      switch (id()) {
        case 'click': if (inside(TARGET, x, y)) next(); break;
        case 'double': if (twice && inside(FOLDER, x, y)) next(); break;
        case 'right': if (s.menu) { if (inside({ ...s.menu, ...MENU }, x, y)) next(); else s.menu = null; } break;
        case 'drag': if (inside({ ...BOX, ...s.box }, x, y)) s.held = { dx: x - s.box.x, dy: y - s.box.y }; break;
        case 'zoom': {
          const i = TILES.findIndex((_, n) => inside(tileAt(n), x, y));
          if (i >= 0 && TILES[i] === TILE_WANTED) next();
          else s.wrong = i >= 0;
          break;
        }
        case 'type': s.focus = inside(FIELD, x, y); break;
        case 'end':
          if (inside(AGAIN, x, y)) go(0);
          else if (inside(CONNECT, x, y)) opts.leave();
          break;
        default:
      }
    }
    function moveTo(m) {
      if (!Number.isFinite(m.x) || !Number.isFinite(m.y)) return;
      s.x = Math.min(W - 1, Math.max(0, m.x * W));
      s.y = Math.min(H - 1, Math.max(0, m.y * H));
      if (s.held) s.box = { x: s.x - s.held.dx, y: s.y - s.held.dy };
    }
    function drop() {
      if (!s.held) return;
      s.held = null;
      const cx = s.box.x + BOX.w / 2, cy = s.box.y + BOX.h / 2;
      if (inside(FRAME, cx, cy)) next();
      else if (cx < 0 || cy < 110 || cx > W || cy > H) s.box = { x: BOX.x, y: BOX.y }; // where it could not be taken again
    }
    function buttons(b) {
      const pressed = b & ~s.b, lifted = s.b & ~b;
      s.b = b;
      if (lifted & LEFT) drop();
      if (pressed & LEFT) down(s.x, s.y, false);
      else if (pressed & RIGHT) down(s.x, s.y, true);
    }
    function type(text) {
      if (!s.focus) return false;
      for (const c of text) {
        if (c === '\n') { if (s.text.trim()) { next(); return true; } } else if (c >= ' ') s.text = [...s.text, c].slice(-40).join('');
      }
      return true;
    }
    function key(m) {
      const mod = /^(Shift|Control|Alt|Meta)(Left|Right)$/.exec(m.code);
      if (mod) { if (m.down) mods.add(mod[1]); else mods.delete(mod[1]); return; }
      if (!m.down || !s.focus) return;
      if (m.code === 'Backspace') { s.text = [...s.text].slice(0, -1).join(''); return; }
      if (m.code === 'Enter' || m.code === 'NumpadEnter') { type('\n'); return; }
      if (mods.has('Control') || mods.has('Alt') || mods.has('Meta')) return;
      type(charOf(m.code, mods.has('Shift'), opts.layout()));
    }

    return {
      state: s,
      step: id,
      says: () => (s.step < STEPS.length ? STEPS[s.step][opts.touch ? 'touch' : 'mouse']() : t('That is all. These work the same with your computer')),
      motion: moveTo,
      input(m) {
        switch (m.t) {
          case 'button': moveTo(m); buttons(m.b | 0); break;
          case 'wheel': {
            moveTo(m);
            if (id() !== 'scroll' || !Number.isFinite(m.dy) || !inside(LIST, s.x, s.y)) break;
            const end = LINES * LINE_H - LIST.h;
            s.scroll = Math.min(end, Math.max(0, s.scroll + m.dy / 1.2)); // a notch of 120 is 100 pixels
            if (s.scroll >= end) next();
            break;
          }
          case 'key': key(m); break;
          case 'text': if (!type(String(m.text))) opts.refused(); break;
          case 'release_all': mods.clear(); buttons(0); break;
          default:
        }
      },
    };
  }

  // ---- The picture ----
  function paint(g, w, client) {
    const s = w.state;
    const rect = (r, fill, line, radius = 14) => {
      g.beginPath();
      if (g.roundRect) g.roundRect(r.x, r.y, r.w, r.h, radius);
      else g.rect(r.x, r.y, r.w, r.h); // older browsers
      if (fill) { g.fillStyle = fill; g.fill(); }
      if (line) { g.strokeStyle = line; g.lineWidth = 4; g.stroke(); }
    };
    // Words, made smaller when they would not fit
    const words = (text, x, y, size, max, align = 'center', color = '#fff') => {
      g.fillStyle = color;
      g.textAlign = align;
      g.textBaseline = 'middle';
      for (; size > 14; size -= 2) {
        g.font = `600 ${size}px system-ui, sans-serif`;
        if (g.measureText(text).width <= max) break;
      }
      g.fillText(text, x, y);
    };
    const inBox = (r, text, size) => words(text, r.x + r.w / 2, r.y + r.h / 2, size, r.w - 20);
    const folder = () => {
      const f = FOLDER;
      rect({ x: f.x, y: f.y + 6, w: 90, h: 60 }, '#c98a1b');
      rect({ x: f.x, y: f.y + 30, w: f.w, h: f.h - 60 }, '#f0b03a');
      words(t('Folder'), f.x + f.w / 2, f.y + f.h - 6, 32, f.w);
    };

    g.fillStyle = '#23405c';
    g.fillRect(0, 0, W, H);
    g.fillStyle = '#152738';
    g.fillRect(0, 0, W, 170);
    const n = STEPS.length, at = s.step;
    words(at < n ? t('Practice {n} of {all}', { n: at + 1, all: n }) : t('Practice'), 24, 56, 36, 600, 'left', '#9ec5e8');
    words(w.says(), 24, 128, 46, W - 48, 'left');
    if (at < n) { rect(SKIP, '#33506c'); inBox(SKIP, t('Skip'), 32); }
    rect(LEAVE, '#33506c');
    inBox(LEAVE, t('End'), 32);

    switch (w.step()) {
      case 'click': rect(TARGET, '#2f7fd1'); inBox(TARGET, t('Button'), 48); break;
      case 'double': folder(); break;
      case 'right':
        folder();
        if (s.menu) {
          const m = { ...s.menu, ...MENU };
          rect(m, '#f4f4f4', '#888');
          words(t('Open'), m.x + 24, m.y + 50, 36, m.w - 48, 'left', '#222');
          words(t('Rename'), m.x + 24, m.y + 130, 36, m.w - 48, 'left', '#222');
        }
        break;
      case 'drag':
        g.setLineDash([16, 12]);
        rect(FRAME, null, '#cfe6ff');
        g.setLineDash([]);
        rect({ ...BOX, ...s.box }, s.held ? '#ffc45c' : '#f0a030');
        break;
      case 'scroll': {
        rect(LIST, '#f4f4f4', '#888');
        g.save();
        g.beginPath();
        g.rect(LIST.x, LIST.y + 4, LIST.w, LIST.h - 8);
        g.clip();
        for (let i = 0; i < LINES; i++) {
          const y = LIST.y + i * LINE_H - s.scroll + LINE_H / 2;
          if (y > LIST.y - LINE_H && y < LIST.y + LIST.h + LINE_H) words(i === LINES - 1 ? t('The end') : t('Line {n}', { n: i + 1 }), LIST.x + 30, y, 36, 500, 'left', '#222');
        }
        g.restore();
        const all = LINES * LINE_H, bar = LIST.h * LIST.h / all;
        rect({ x: LIST.x + LIST.w - 18, y: LIST.y + s.scroll * LIST.h / all, w: 12, h: bar }, '#999', null, 6);
        break;
      }
      case 'zoom':
        TILES.forEach((d, i) => { const r = tileAt(i); rect(r, '#e8eef4', null, 6); words(String(d), r.x + TILE / 2, r.y + TILE / 2 + 1, 24, TILE, 'center', '#222'); });
        if (s.wrong) words(t('That was another number'), W / 2, 560, 36, 900, 'center', '#ffd27a');
        break;
      case 'type': {
        rect(FIELD, '#fff', s.focus ? '#5aa9ff' : '#888');
        words(s.text, FIELD.x + 24, FIELD.y + FIELD.h / 2, 48, FIELD.w - 60, 'left', '#111');
        if (s.focus && s.text === '') rect({ x: FIELD.x + 22, y: FIELD.y + 22, w: 4, h: FIELD.h - 44 }, '#111', null, 0);
        break;
      }
      default:
        rect(AGAIN, '#33506c');
        inBox(AGAIN, t('Again'), 40);
        rect(CONNECT, '#2f7fd1');
        inBox(CONNECT, t('Connect to the computer'), 40);
    }
    // Where the last click arrived
    const age = s.click ? performance.now() - s.click.at : 1e9;
    if (age < 500) {
      g.beginPath();
      g.arc(s.click.x, s.click.y, 14 + age / 12, 0, 7);
      g.strokeStyle = `rgba(255,255,255,${1 - age / 500})`;
      g.lineWidth = 5;
      g.stroke();
    }
    if (!client) arrow(g, s.x, s.y);
  }
  function arrow(g, x, y) {
    g.beginPath();
    [[0, 0], [0, 26], [7, 20], [12, 31], [17, 29], [12, 18], [21, 18]].forEach(([dx, dy], i) => (i ? g.lineTo(x + dx, y + dy) : g.moveTo(x + dx, y + dy)));
    g.closePath();
    g.fillStyle = '#fff';
    g.strokeStyle = '#111';
    g.lineWidth = 2;
    g.fill();
    g.stroke();
  }

  const api = { W, H, STEPS, charOf, createWorld };
  if (node) { module.exports = api; return; }

  // ---- In place of the connection ----
  const touch = root.matchMedia('(pointer: coarse)').matches;
  const canvas = document.createElement('canvas');
  canvas.width = W;
  canvas.height = H;
  const g = canvas.getContext('2d');
  let peer = null, frames = 0, client = false, dirty = true;
  const toPage = (name, m) => { if (peer) peer.say(name, m); };
  const world = createWorld({
    touch,
    layout: () => root.Y2KeyInput.hostLayout(),
    leave: () => location.assign('/'),
    refused: () => toPage('control', { type: 'text_undelivered' }),
  });
  class Channel extends EventTarget {
    constructor(label) { super(); this.label = label; this.readyState = 'connecting'; this.bufferedAmount = 0; }
    fire(type, init) {
      const ev = Object.assign(new Event(type), init);
      const f = this['on' + type];
      if (f) f.call(this, ev);
      this.dispatchEvent(ev);
    }
    send(data) {
      if (this.readyState !== 'open') throw new DOMException('not open', 'InvalidStateError');
      if (typeof data !== 'string') return;
      const m = JSON.parse(data);
      dirty = true;
      if (this.label === 'motion') { world.motion(m); pointer(); }
      if (this.label === 'input') world.input(m);
      if (this.label === 'control' && m.type === 'set_cursor_mode') cursorMode(m.mode === 'client');
    }
    close() { this.readyState = 'closed'; }
  }
  const pointer = () => toPage('cursor', { id: 1, x: world.state.x / W, y: world.state.y / H, host: false });
  function cursorMode(yes) {
    client = yes;
    toPage('control', { type: 'cursor_mode', mode: yes ? 'client' : 'embedded', modes: ['client', 'embedded'] });
  }
  function cursorShape() {
    const c = document.createElement('canvas');
    c.width = c.height = 36;
    arrow(c.getContext('2d'), 2, 2);
    return { type: 'cursor_shape', id: 1, w: 36, h: 36, hx: 2, hy: 2, dw: 36 / W, dh: 36 / H, png: c.toDataURL('image/png').split(',')[1] };
  }

  root.RTCPeerConnection = class {
    constructor() { this.connectionState = 'new'; this.channels = {}; this.lines = []; peer = this; }
    addTransceiver() { const x = { receiver: {}, currentDirection: 'recvonly' }; this.lines.push(x); return x; }
    getTransceivers() { return this.lines; }
    getReceivers() { return this.lines.map((l) => l.receiver); }
    createDataChannel(label) { return (this.channels[label] = new Channel(label)); }
    async createOffer() { return { type: 'offer', sdp: '' }; }
    async setLocalDescription(d) { this.localDescription = d; }
    async setRemoteDescription(d) { this.remoteDescription = d; this.open(); }
    async addIceCandidate() { /* none come */ }
    async getStats() {
      return new Map([['v', { type: 'inbound-rtp', kind: 'video', framesDecoded: frames, timestamp: performance.now() }]]);
    }
    open() {
      const stream = canvas.captureStream(30);
      if (this.ontrack) this.ontrack({ track: stream.getVideoTracks()[0], streams: [stream], receiver: this.lines[0].receiver });
      this.connectionState = 'connected';
      if (this.onconnectionstatechange) this.onconnectionstatechange();
      for (const c of Object.values(this.channels)) { c.readyState = 'open'; c.fire('open'); }
      this.say('control', { type: 'helper', connected: true, platform: 'linux', capabilities: [] });
      this.say('control', { type: 'video_info', width: W, height: H, fps: 30 });
      this.say('control', cursorShape());
      cursorMode(true);
      pointer();
    }
    say(name, m) {
      const c = this.channels[name];
      if (c && c.readyState === 'open') c.fire('message', { data: JSON.stringify(m) });
    }
    close() {
      this.connectionState = 'closed';
      for (const c of Object.values(this.channels)) c.close();
      if (peer === this) peer = null;
    }
  };

  root.WebSocket = class {
    constructor() {
      this.readyState = 0;
      setTimeout(() => { if (this.readyState === 0) { this.readyState = 1; if (this.onopen) this.onopen(); } }, 0);
    }
    send(data) {
      if (JSON.parse(data).type === 'offer') setTimeout(() => { if (this.onmessage) this.onmessage({ data: JSON.stringify({ type: 'answer', sdp: '' }) }); }, 0);
    }
    close() { this.readyState = 3; }
  };
  Object.assign(root.WebSocket, { CONNECTING: 0, OPEN: 1, CLOSING: 2, CLOSED: 3 });

  // The session is that of the gateway (the Japanese dictionary, the gestures of this passkey), without what belongs to
  // a connection. Without a gateway it is made up; that opens nothing, as there is nobody to ask
  const realFetch = root.fetch.bind(root);
  root.fetch = async (url, opt) => {
    if (url !== '/api/session') return realFetch(url, opt);
    let s = { authenticated: true };
    try { s = await (await realFetch(url, opt)).json(); } catch (_) { /* no gateway */ }
    for (const k of ['settings_trial', 'settings_edited', 'sound', 'two_networks', 'shell']) delete s[k];
    return new Response(JSON.stringify(s), { headers: { 'Content-Type': 'application/json' } });
  };

  // What is typed for practice is not worth learning
  const NOT_KEPT = ['y2-remote.suggest.words2', 'y2-remote.ja-words'];
  const { setItem, removeItem } = Storage.prototype;
  Storage.prototype.setItem = function (k, v) { if (!NOT_KEPT.includes(k)) setItem.call(this, k, v); };
  Storage.prototype.removeItem = function (k) { if (!NOT_KEPT.includes(k)) removeItem.call(this, k); };
  // Nor are the words of the real page forgotten here: the button must not say that they were
  const forget = document.getElementById('sug-forget');
  if (forget) forget.disabled = true;

  let drawn = 0;
  (function draw(ts) {
    // At rest a few pictures a second, so that the page sees that the video goes on
    const ripple = world.state.click && performance.now() - world.state.click.at < 550;
    if (dirty || ripple || ts - drawn > 200) { dirty = false; drawn = ts; paint(g, world, client); frames++; }
    requestAnimationFrame(draw);
  })(0);

  // The last line: app.js connects only if this is here, so nothing above may be missing
  root.Y2Practice = { world };
})(typeof window !== 'undefined' ? window : globalThis);
