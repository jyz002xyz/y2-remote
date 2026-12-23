// The y2-remote key row (2026-12-21): keys the iOS software keyboard does not have (modifiers, Esc, Tab, arrows, Home
// and End, F1 to F12, the input source key), labelled for the host's OS. Also meant for the own keyboard of the
// two-screen layout later (the key definitions and the modifier state machine are here; app.js only draws and sends).
//
// Modifiers: one tap applies the modifier to the next key only ("once"); two taps within DOUBLE_MS lock it (it is then
// held down on the host, so Alt+Tab works: lock Alt, press Tab a few times, unlock); a tap on a locked modifier
// unlocks it. A long press (LONG_MS) presses and releases that modifier alone (the Windows key opens the Start menu).
// A character typed on the iOS keyboard while a modifier is on is sent as the key at that character's position on the
// host's layout (Ctrl once + "c" sends ControlLeft down, KeyC down, KeyC up, ControlLeft up).
//
// Loaded with <script> it defines window.Y2SoftKeys; required from Node it sets module.exports (unit tests).
(function (root) {
  'use strict';

  // Messages translated when shown (Y2I18n.msg); key labels that are symbols or Latin names stay as they are
  const msg = (key, vars) => ({ key, vars: vars || null });

  const DOUBLE_MS = 300; // two taps within this time lock a modifier
  const LONG_MS = 500;   // a press this long sends the modifier alone

  // KEY mods bits (as in app.js mods(): Shift 1, Ctrl 2, Alt 4, Meta 8)
  const MOD_BITS = { ShiftLeft: 1, ControlLeft: 2, AltLeft: 4, MetaLeft: 8 };

  // osOf maps the helper's platform to the labels used: windows, macos, or linux (linux-wayland, linux-x11, mock and
  // unknown)
  function osOf(platform) {
    if (platform === 'windows') return 'windows';
    if (platform === 'macos') return 'macos';
    return 'linux';
  }

  const MODS = {
    windows: [['ctrl', 'ControlLeft', 'Ctrl'], ['meta', 'MetaLeft', 'Win'], ['alt', 'AltLeft', 'Alt'], ['shift', 'ShiftLeft', 'Shift']],
    linux: [['ctrl', 'ControlLeft', 'Ctrl'], ['meta', 'MetaLeft', 'Super'], ['alt', 'AltLeft', 'Alt'], ['shift', 'ShiftLeft', 'Shift']],
    macos: [['ctrl', 'ControlLeft', '\u2303'], ['alt', 'AltLeft', '\u2325'], ['meta', 'MetaLeft', '\u2318'], ['shift', 'ShiftLeft', '\u21e7']],
  };

  const key = (id, code, label, extra) => ({ id, code, label, ...extra });

  // keySet returns the row for a host: { os, mods: [{ id, code, label }], pages: [[key...], [key...]] }.
  // A key is { id, code, label } or, for a combination, { id, combo: [codes...], label } (pressed in order, released
  // in reverse). label is a string or a message
  function keySet(platform, layout) {
    const os = osOf(platform);
    const mods = MODS[os].map(([id, code, label]) => ({ id, code, label }));
    const page1 = [
      key('esc', 'Escape', 'Esc'), key('tab', 'Tab', 'Tab'),
      key('left', 'ArrowLeft', '\u2190'), key('down', 'ArrowDown', '\u2193'),
      key('up', 'ArrowUp', '\u2191'), key('right', 'ArrowRight', '\u2192'),
    ];
    // The input source key: one per host (two on macOS)
    if (os === 'windows') {
      page1.push(layout === 'jp'
        ? key('ime', 'Backquote', msg('Hankaku/Zenkaku'))
        : key('ime', null, 'Alt+`', { combo: ['AltLeft', 'Backquote'] }));
    } else if (os === 'macos') {
      page1.push(key('eisu', 'Lang2', msg('Eisu')), key('kana', 'Lang1', msg('Kana')));
    } else {
      page1.push(key('ime', null, msg('Input source'), { combo: ['MetaLeft', 'Space'] }));
    }
    const page2 = [
      key('home', 'Home', 'Home'), key('end', 'End', 'End'), key('pgup', 'PageUp', 'PgUp'), key('pgdn', 'PageDown', 'PgDn'),
      key('del', 'Delete', os === 'macos' ? '\u2326' : 'Del'),
    ];
    if (os !== 'macos') page2.push(key('ins', 'Insert', 'Ins'));
    for (let i = 1; i <= 12; i++) page2.push(key('f' + i, 'F' + i, 'F' + i));
    return { os, mods, pages: [page1, page2] };
  }

  // createMods is the modifier state machine. mods are the row's modifiers ({ id, code }). now() gives milliseconds
  // (performance.now in the page; a fake clock in tests). The methods return the KEY events to send now, in order:
  // [{ code, down, mods }] where mods are the bits of the modifiers held on the host after that event
  function createMods(mods, now) {
    now = now || (() => Date.now());
    const byId = new Map(mods.map((m) => [m.id, { id: m.id, code: m.code, state: 'off', at: -Infinity }]));
    const held = new Set(); // modifier codes held down on the host by this machine (locked ones)
    const bits = () => { let b = 0; for (const c of held) b |= MOD_BITS[c] || 0; return b; };
    const ev = (code, down) => {
      if (code in MOD_BITS) { if (down) held.add(code); else held.delete(code); }
      return { code, down, mods: bits() };
    };
    let pending = null; // a physical key pressed with "once" modifiers: { code, once: [codes] }

    function state(id) { const m = byId.get(id); return m ? m.state : 'off'; }
    function active() { for (const m of byId.values()) if (m.state !== 'off') return true; return false; }
    function onceCodes() { return [...byId.values()].filter((m) => m.state === 'once').map((m) => m.code); }
    function consume() { for (const m of byId.values()) if (m.state === 'once') m.state = 'off'; }

    // tap: off -> once; once -> locked (within DOUBLE_MS, held down on the host) or off; locked -> off (released)
    function tap(id) {
      const m = byId.get(id);
      if (!m) return [];
      const t = now();
      if (m.state === 'off') { m.state = 'once'; m.at = t; return []; }
      if (m.state === 'once') {
        if (t - m.at <= DOUBLE_MS) { m.state = 'locked'; return [ev(m.code, true)]; }
        m.state = 'off';
        return [];
      }
      m.state = 'off';
      return [ev(m.code, false)];
    }

    // alone (long press): the modifier pressed and released by itself. A locked one is already down: only its release
    function alone(id) {
      const m = byId.get(id);
      if (!m) return [];
      const was = m.state;
      m.state = 'off';
      if (was === 'locked') return [ev(m.code, false)];
      return [ev(m.code, true), ev(m.code, false)];
    }

    // press: one complete key press with the modifiers that are on (and Shift when shift is true and Shift is not
    // already on). "once" modifiers are pressed around it and turned off afterwards
    function press(code, shift) {
      const once = onceCodes();
      const out = once.map((c) => ev(c, true));
      const addShift = shift && !held.has('ShiftLeft') && !once.includes('ShiftLeft');
      if (addShift) out.push(ev('ShiftLeft', true));
      out.push(ev(code, true), ev(code, false));
      if (addShift) out.push(ev('ShiftLeft', false));
      for (const c of [...once].reverse()) out.push(ev(c, false));
      consume();
      return out;
    }

    // combo: a key of the row that is a combination (Alt+` and the like), with the modifiers that are on
    function combo(codes) {
      const once = onceCodes().filter((c) => !codes.includes(c));
      const extra = codes.slice(0, -1).filter((c) => !held.has(c));
      const out = [...once, ...extra].map((c) => ev(c, true));
      const last = codes[codes.length - 1];
      out.push(ev(last, true), ev(last, false));
      for (const c of [...once, ...extra].reverse()) out.push(ev(c, false));
      consume();
      return out;
    }

    // keyDown / keyUp: a physical key (with a code) pressed while modifiers are on. The "once" modifiers stay down
    // until that key is released. Its auto-repeat is a keyDown of the same key: only the key again
    function keyDown(code) {
      if (pending) return [ev(code, true)]; // a second key while the first is held: as it is
      const once = onceCodes();
      consume();
      pending = { code, once };
      return [...once.map((c) => ev(c, true)), ev(code, true)];
    }
    function keyUp(code) {
      if (!pending || pending.code !== code) return [ev(code, false)];
      const once = pending.once;
      pending = null;
      return [ev(code, false), ...[...once].reverse().map((c) => ev(c, false))];
    }

    // clear turns every modifier off without sending anything (after release_all, which releases them on the host).
    // Returns whether anything was on
    function clear() {
      const was = active() || held.size > 0 || pending !== null;
      for (const m of byId.values()) m.state = 'off';
      held.clear();
      pending = null;
      return was;
    }

    // dropOnce turns the "once" modifiers off (a character that cannot be combined, composition)
    function dropOnce() { const was = onceCodes().length > 0; consume(); return was; }

    // pendingCode is the physical key pressed with "once" modifiers and not released yet (null when none)
    function pendingCode() { return pending ? pending.code : null; }

    return { state, active, tap, alone, press, combo, keyDown, keyUp, pendingCode, clear, dropOnce, heldBits: bits };
  }

  // charKey decides what a character typed on the iOS keyboard becomes while modifiers are on: the key at its position
  // on the host's layout ({ code, shift }), or null when it has none (kana and the like). charToKey is
  // Y2KeyInput.charToKey
  function charKey(text, layout, charToKey) {
    const chars = [...(text || '')];
    if (chars.length !== 1) return null;
    // A character that itself needs Option (the backslash on a Mac's JIS keyboard) is not combined with other modifiers
    try { const k = charToKey(chars[0], layout); return k && !k.alt ? k : null; } catch (_) { return null; }
  }

  // ---- The own keyboard of the notebook layout (Duo stage 2, 2026-12-22) ----
  // padKeys returns the rows of the keyboard drawn under the video when the screen is split in two (folded iPhone Duo,
  // or the HUD switch): [[key...] x 6]. A key is
  //   { id, code, label, shiftLabel?, w, kind: 'key' | 'mod' | 'ios' | 'ja' | 'layout', repeat? }  (combination keys:
  //   combo instead of code; 'ios', 'ja' and 'layout' are handled by app.js and send nothing themselves)
  // w is its width relative to the other keys of its row (each row fills the width). The rows from the digits to Z are
  // PAD_UNITS wide each and drawn on that common scale, so that the letters stand against each other as on a real
  // keyboard (home position, 2026-12-23): A 0.25 keys right of Q, Z 0.5 right of A. Labels follow the host's layout
  // (us or jp; symbols from symbols = Y2KeyChars.SYMBOLS) and OS (modifier names, the input source key). Modifiers have
  // the ids of keySet (they share the modifier state machine with the key row).
  const REPEAT_CODES = new Set(['Backspace', 'Delete', 'ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown', 'Space', 'Enter', 'Tab']);
  const PAD_UNITS = 15;
  function padKeys(platform, layout, symbols) {
    const os = osOf(platform);
    const jp = layout === 'jp';
    const table = (symbols && symbols[jp ? 'jp' : 'us']) || {};
    // code -> [plain, shifted] from the symbol table
    const labels = {};
    for (const [ch, [code, shift]] of Object.entries(table)) {
      if (ch === ' ') continue;
      labels[code] = labels[code] || [null, null];
      labels[code][shift ? 1 : 0] = ch;
    }
    if (jp && os === 'macos') {
      // What these two keys type on a Mac's JIS keyboard
      labels.IntlRo = ['_', '_'];
      labels.IntlYen = ['\u00a5', '|'];
    }
    const k = (code, w, extra) => {
      let label = code, shiftLabel;
      if (/^Key[A-Z]$/.test(code)) { label = code.slice(3).toLowerCase(); shiftLabel = code.slice(3); }
      else if (/^Digit\d$/.test(code)) { label = code.slice(5); shiftLabel = (labels[code] && labels[code][1]) || label; }
      else if (labels[code]) { label = labels[code][0] || labels[code][1]; shiftLabel = labels[code][1] || label; }
      return { id: 'k-' + code, code, label, shiftLabel, w: w || 1, kind: 'key', repeat: REPEAT_CODES.has(code), ...extra };
    };
    const letters = (s) => [...s].map((c) => k('Key' + c));
    const digits = () => [...'1234567890'].map((d) => k('Digit' + d));
    const fn = [];
    for (let i = 1; i <= 12; i++) fn.push(k('F' + i, 1, { label: 'F' + i }));
    const row0 = [k('Escape', 1.2, { label: 'Esc' }), ...fn,
      k('AudioVolumeMute', 1, { label: '\u{1F507}' }), k('AudioVolumeDown', 1, { label: '\u{1F509}' }),
      k('AudioVolumeUp', 1, { label: '\u{1F50A}' }), k('MediaPlayPause', 1, { label: '\u23EF' })];
    const bs = k('Backspace', jp ? 1 : 2, { label: os === 'macos' ? '\u232B' : 'BS' });
    const tab = k('Tab', 1.5, { label: 'Tab' });
    // tall: the key reaches down into the next row, where it is this wide (the right edges are in line)
    const enter = (w, extra) => k('Enter', w, { label: os === 'macos' ? '\u21A9' : 'Enter', ...extra });
    // o: { w, right (the right Shift), home (the Ctrl left of A) }: another key of the same modifier
    const mod = (id, o) => {
      const m = MODS[os].find((x) => x[0] === id);
      const tail = o && o.right ? '-r' : o && o.home ? '-a' : '';
      return { id: 'm-' + id + tail, mod: id, code: m[1], label: m[2], w: (o && o.w) || 1.3, kind: 'mod' };
    };
    const ctrl = mod('ctrl', { w: 1.75, home: true });
    let row1, row2, row3, row4;
    if (jp) {
      // Enter is one key over two rows: it belongs to the Q row and also fills the end of the A row (tall)
      row1 = [k('Backquote', 1, { label: msg('Han/Zen') }), ...digits(), k('Minus'), k('Equal'), k('IntlYen'), bs];
      row2 = [tab, ...letters('QWERTYUIOP'), k('BracketLeft'), k('BracketRight'), enter(1.5, { tall: 1.25 })];
      row3 = [ctrl, ...letters('ASDFGHJKL'), k('Semicolon'), k('Quote'), k('Backslash')];
      row4 = [mod('shift', { w: 2.25 }), ...letters('ZXCVBNM'), k('Comma'), k('Period'), k('Slash'), k('IntlRo'), mod('shift', { w: 1.75, right: true })];
    } else {
      row1 = [k('Backquote'), ...digits(), k('Minus'), k('Equal'), bs];
      row2 = [tab, ...letters('QWERTYUIOP'), k('BracketLeft'), k('BracketRight'), k('Backslash', 1.5)];
      row3 = [ctrl, ...letters('ASDFGHJKL'), k('Semicolon'), k('Quote'), enter(2.25)];
      row4 = [mod('shift', { w: 2.25 }), ...letters('ZXCVBNM'), k('Comma'), k('Period'), k('Slash'), mod('shift', { w: 2.75, right: true })];
    }
    // The bottom row: the Japanese input switch (J1; app.js), the OS's modifiers, the input source key(s), Space, the
    // switch to the iOS keyboard, the arrows
    const row5 = [{ id: 'ja', label: '\u3042', w: 1.2, kind: 'ja' }, ...MODS[os].filter((m) => m[0] !== 'shift').map((m) => mod(m[0]))];
    const space = k('Space', 4, { label: '' });
    if (jp && os !== 'macos') {
      row5.push(k('NonConvert', 1.3, { label: msg('Muhenkan') }), space, k('Convert', 1.3, { label: msg('Henkan') }), k('KanaMode', 1.3, { label: msg('Kana') }));
    } else if (os === 'macos') {
      row5.push(k('Lang2', 1.3, { label: msg('Eisu') }), space, k('Lang1', 1.3, { label: msg('Kana') }));
    } else if (os === 'windows') {
      row5.push({ id: 'k-ime', combo: ['AltLeft', 'Backquote'], label: 'Alt+`', w: 1.4, kind: 'key' }, space);
    } else {
      row5.push({ id: 'k-ime', combo: ['MetaLeft', 'Space'], label: msg('Input source'), w: 1.6, kind: 'key' }, space);
    }
    // 'layout': to the 12-key layout of the Japanese input (J2; shown only while it is on, app.js)
    row5.push({ id: 'layout', label: '12', w: 1, kind: 'layout' }, { id: 'ios', label: '\u2328', w: 1.2, kind: 'ios' },
      k('ArrowLeft', 1, { label: '\u2190' }), k('ArrowDown', 1, { label: '\u2193' }), k('ArrowUp', 1, { label: '\u2191' }), k('ArrowRight', 1, { label: '\u2192' }));
    return [row0, row1, row2, row3, row4, row5];
  }

  // tallKeyPath is the outline (an SVG path) of a key over two rows, a box of w x h px whose bottom left is cut out: the
  // cut is notch px wide and starts h1 px from the top. r: the radius of the corners; inset: this far inside the outline
  // (the border's inner edge). A narrow notch has smaller corners, so that its two fit into it
  function tallKeyPath(w, h, h1, notch, r, inset) {
    const d = inset || 0;
    const q = Math.min(r, notch / 2);
    const n = (v) => String(Math.round(v * 100) / 100);
    const arc = (rad, sweep, x, y) => `A${n(rad)} ${n(rad)} 0 0 ${sweep} ${n(x)} ${n(y)}`;
    const c = Math.max(0, r - d), e = Math.max(0, q - d), v = q + d; // corners; the one above the notch; the notch's own
    const R = w - d, B = h - d, S = h1 - d, N = notch + d;
    return `M${n(d + c)} ${n(d)}H${n(R - c)}${arc(c, 1, R, d + c)}V${n(B - c)}${arc(c, 1, R - c, B)}` +
      `H${n(N + c)}${arc(c, 1, N, B - c)}V${n(S + v)}${arc(v, 0, N - v, S)}` +
      `H${n(d + e)}${arc(e, 1, d, S - e)}V${n(d + c)}${arc(c, 1, d + c, d)}Z`;
  }

  // createKeyPad tells key taps from multi-finger gestures on the own keyboard (G2): a key is sent when its finger
  // lifts, so when three or more fingers touch it at almost the same time (within GESTURE_MS of the first of them) the
  // keys not sent yet are dropped and the fingers become a gesture (the caller hands them to the trackpad recognizer).
  // A key that repeats (Backspace, the arrows, ...) is sent while held, after REPEAT_DELAY_MS and then every REPEAT_MS;
  // a modifier held LONG_MS is "alone" (see createMods). Two fingers are two key taps.
  // A key with flick: true (the kana keys of the 12-key layout, J2) also has a direction: where its finger moved
  // before it lifted (opts.dirOf(dx, dy) -> 'c' | 'l' | 'u' | 'r' | 'd'; move(id, x, y) reports the finger).
  // Swipe typing (E2): a finger alone on the keyboard that started on a key opts.swipe(key) answers for (the size of a
  // key { w, h }; null: not here, not now) becomes a swipe when it is SWIPE_START keys (and SWIPE_MIN_PX) away from
  // where it touched; its key is not sent then. Lifted within SWIPE_MIN_MS it was a tap that slipped: the key is sent.
  // Another finger ends it: within GESTURE_MS the first finger is an ordinary key again (typing with two fingers, or
  // the first of three), later the swipe is dropped. A finger that joins another one never swipes.
  // opts: { emit(action), now() -> ms, setTimer(fn, ms) -> id, clearTimer(id), dirOf, swipe }. Actions:
  //   { t: 'swipe', phase, key, path }  phase 'start' | 'move' | 'end' | 'cancel'; path: [{ x, y }] from the touch on
  //   { t: 'key', key, dir }      a key tapped (sent on the lift; for a modifier, its tap; dir for a flick key)
  //   { t: 'flick', key, dir }    the direction of a flick key's finger changed (for drawing the guide)
  //   { t: 'repeat', key }        a key sent while held (the first one and each repeat)
  //   { t: 'alone', key }         a modifier held long
  //   { t: 'gesture', ids }       these fingers are a gesture now (their keys were dropped)
  //   { t: 'press', key, on }     a key is shown pressed or not (for drawing)
  const GESTURE_MS = 100, REPEAT_DELAY_MS = 400, REPEAT_MS = 50;
  // (of FUTO's recorded swipes 99.9 % are longer than both)
  const SWIPE_START = 0.8, SWIPE_MIN_PX = 24, SWIPE_MIN_MS = 100;
  const SWIPE_MAX_POINTS = 1500;
  function createKeyPad(opts) {
    const emit = opts.emit;
    const now = opts.now || (() => Date.now());
    const setTimer = opts.setTimer || ((fn, ms) => setTimeout(fn, ms));
    const clearTimer = opts.clearTimer || ((id) => clearTimeout(id));
    const touches = new Map(); // id -> { key, t, timer, done }
    function stop(p) { if (p.timer !== null) { clearTimer(p.timer); p.timer = null; } }
    const dirOf = opts.dirOf || (() => 'c');
    function down(id, key, x, y) {
      const t = now();
      const p = { key, t, timer: null, done: false, x0: x || 0, y0: y || 0, dir: 'c', size: null, path: null, swiping: false };
      for (const q of touches.values()) endSwipe(q, t);
      if (key && touches.size === 0 && opts.swipe) p.size = opts.swipe(key);
      if (p.size) p.path = [{ x: p.x0, y: p.y0 }];
      touches.set(id, p);
      if (key) emit({ t: 'press', key, on: true });
      // three or more fingers that all touched within GESTURE_MS: a gesture
      const live = [...touches.entries()].filter(([, q]) => !q.done);
      if (live.length >= 3 && t - Math.min(...live.map(([, q]) => q.t)) <= GESTURE_MS) {
        // (the caller does not report their lift here: forgotten now, or no finger would be alone again)
        for (const [i, q] of live) { stop(q); touches.delete(i); if (q.key) emit({ t: 'press', key: q.key, on: false }); }
        emit({ t: 'gesture', ids: live.map(([i]) => i) });
        return;
      }
      if (!key) return;
      if (key.repeat) {
        const again = () => { emit({ t: 'repeat', key }); p.timer = setTimer(again, REPEAT_MS); };
        p.timer = setTimer(() => { p.repeated = true; again(); }, REPEAT_DELAY_MS);
      } else if (key.kind === 'mod') {
        p.timer = setTimer(() => { p.timer = null; p.done = true; emit({ t: 'alone', key }); }, LONG_MS);
      }
    }
    // another finger came: q does not swipe any more
    function endSwipe(q, t) {
      q.path = null;
      if (!q.swiping) return;
      q.swiping = false;
      emit({ t: 'swipe', phase: 'cancel', key: q.key });
      if (t - q.t <= GESTURE_MS) emit({ t: 'press', key: q.key, on: true });
      else q.done = true;
    }
    function up(id, x, y) {
      const p = touches.get(id);
      if (!p) return;
      if (p.swiping && x !== undefined) p.path.push({ x, y });
      touches.delete(id);
      stop(p);
      if (p.swiping) {
        if (now() - p.t >= SWIPE_MIN_MS) { emit({ t: 'swipe', phase: 'end', key: p.key, path: p.path }); return; }
        emit({ t: 'swipe', phase: 'cancel', key: p.key });
        emit({ t: 'key', key: p.key });
        return;
      }
      if (p.key) emit({ t: 'press', key: p.key, on: false });
      if (p.done || p.repeated || !p.key) return;
      emit(p.key.flick ? { t: 'key', key: p.key, dir: p.dir } : { t: 'key', key: p.key });
    }
    function move(id, x, y) {
      const p = touches.get(id);
      if (p && p.path && !p.done) {
        if (p.path.length < SWIPE_MAX_POINTS) p.path.push({ x, y });
        if (p.swiping) { emit({ t: 'swipe', phase: 'move', key: p.key, path: p.path }); return; }
        const dx = x - p.x0, dy = y - p.y0;
        if (Math.hypot(dx / p.size.w, dy / p.size.h) < SWIPE_START || Math.hypot(dx, dy) < SWIPE_MIN_PX) return;
        p.swiping = true;
        stop(p);
        emit({ t: 'press', key: p.key, on: false });
        emit({ t: 'swipe', phase: 'start', key: p.key, path: p.path });
        return;
      }
      if (!p || p.done || !p.key || !p.key.flick) return;
      const d = dirOf(x - p.x0, y - p.y0);
      if (d === p.dir) return;
      p.dir = d;
      emit({ t: 'flick', key: p.key, dir: d });
    }
    // cancel: the finger was taken away (pointercancel): nothing is sent for it
    function cancel(id) {
      const p = touches.get(id);
      if (!p) return;
      touches.delete(id);
      stop(p);
      if (p.swiping) emit({ t: 'swipe', phase: 'cancel', key: p.key });
      else if (p.key) emit({ t: 'press', key: p.key, on: false });
    }
    function reset() { for (const id of [...touches.keys()]) cancel(id); }
    return { down, move, up, cancel, reset, size: () => touches.size };
  }

  // Four-finger swipes on the trackpad (G1): public shortcuts of each OS (no private mechanisms)
  const SWIPE4 = {
    windows: { left: ['MetaLeft', 'ControlLeft', 'ArrowLeft'], right: ['MetaLeft', 'ControlLeft', 'ArrowRight'], up: ['MetaLeft', 'Tab'] },
    linux: { left: ['MetaLeft', 'PageUp'], right: ['MetaLeft', 'PageDown'], up: ['MetaLeft'] },
    macos: { left: ['ControlLeft', 'ArrowLeft'], right: ['ControlLeft', 'ArrowRight'], up: ['ControlLeft', 'ArrowUp'] },
  };
  function swipeKeys(platform, dir) { return (SWIPE4[osOf(platform)] || {})[dir] || null; }

  // Notices
  const notices = {
    notCombinable: () => msg('This character cannot be combined with a modifier key'),
    composing: () => msg('Use modifier keys with the English keyboard'),
  };

  const api = { DOUBLE_MS, LONG_MS, MOD_BITS, GESTURE_MS, REPEAT_DELAY_MS, REPEAT_MS,
    SWIPE_START, SWIPE_MIN_PX, SWIPE_MIN_MS, osOf, keySet, createMods, charKey,
    PAD_UNITS, padKeys, tallKeyPath, createKeyPad, swipeKeys, notices };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2SoftKeys = api;
})(typeof window !== 'undefined' ? window : this);
