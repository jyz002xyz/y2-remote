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

  // pressTimer calls fn when a finger that touches now has rested for ms; set gets the timer, to stop it when the finger
  // lifts. When the page was busy and is late by LATE_MS or more, the finger may have lifted long ago, with the page not
  // told yet: it waits LATE_WAIT_MS more for it, or a short tap would be a long press, or a key pressed twice. After that it
  // waits again only when it is late by LATE_WAIT_MS (a page that is always a little late would put off every repeat), at
  // most LATE_TIMES times in all. clock: the time it is for the page, not that of a touch
  const LATE_MS = 20, LATE_WAIT_MS = 100, LATE_TIMES = 5;
  function pressTimer(set, fn, clock, ms = LONG_MS, setTimer = (f, d) => setTimeout(f, d), times = LATE_TIMES) {
    const t = clock();
    set(setTimer(() => {
      if (times > 0 && clock() - t >= ms + (times === LATE_TIMES ? LATE_MS : LATE_WAIT_MS)) pressTimer(set, fn, clock, LATE_WAIT_MS, setTimer, times - 1);
      else fn();
    }, ms));
  }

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
      const locked = [...byId.values()].find((m) => m.code === last && m.state === 'locked');
      if (locked) { // as in alone: it is down already
        locked.state = 'off';
        out.push(ev(last, false));
      } else {
        out.push(ev(last, true), ev(last, false));
      }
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

  // keyMaker makes the keys of both layouts (padKeys, bigKeys) for a host: k(code, w, extra), mod(id, o),
  // enter(w, extra); labels: code -> [plain, shifted]
  function keyMaker(platform, layout, symbols) {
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
    // tall: the key reaches down into the next row, where it is this wide (the right edges are in line)
    const enter = (w, extra) => k('Enter', w, { label: os === 'macos' ? '\u21A9' : 'Enter', ...extra });
    // o: { w, right (the right Shift), home (the Ctrl left of A) }: another key of the same modifier
    const mod = (id, o) => {
      const m = MODS[os].find((x) => x[0] === id);
      const tail = o && o.right ? '-r' : o && o.home ? '-a' : '';
      return { id: 'm-' + id + tail, mod: id, code: m[1], label: m[2], w: (o && o.w) || 1.3, kind: 'mod' };
    };
    // ch, a symbol, as its key on the host's layout, with Shift when it needs it
    const sym = (ch, w) => {
      // The backslash of a Mac's JIS keyboard is Option and the Yen key (as in keyinput.js charToKey)
      if (ch === '\\' && jp && os === 'macos') return { id: 's-backslash', combo: ['AltLeft', 'IntlYen'], label: ch, w: w || 1, kind: 'key', repeat: false };
      const [code, shift] = table[ch];
      const id = 's-' + code + (shift ? '-s' : '');
      // (with Shift on, a key without it types its other character; one with it stays the same)
      return { id, code, label: ch, shiftLabel: shift ? ch : (labels[code][1] || ch), shift, w: w || 1, kind: 'key', repeat: false };
    };
    const syms = (s) => [...s].map((ch) => sym(ch));
    const to = (p, label, w) => ({ id: 'p-' + p, page: p, label, w, kind: 'page' });
    const gap = (near) => ({ id: 'g-' + near, near, w: 0.5, kind: 'gap' });
    const sound = () => [k('AudioVolumeMute', 1, { label: '\u{1F507}' }), k('AudioVolumeDown', 1, { label: '\u{1F509}' }),
      k('AudioVolumeUp', 1, { label: '\u{1F50A}' }), k('MediaPlayPause', 1, { label: '\u23EF' })];
    const fkeys = () => Array.from({ length: 12 }, (_, i) => k('F' + (i + 1), 1, { label: 'F' + (i + 1) }));
    const arrow = (dir, w) => k('Arrow' + dir, w, { label: { Left: '\u2190', Down: '\u2193', Up: '\u2191', Right: '\u2192' }[dir] });
    const back = (w) => k('Backspace', w, { label: os === 'macos' ? '\u232B' : 'BS' });
    const del = (w) => k('Delete', w, { label: os === 'macos' ? '\u2326' : 'Del' });
    return { os, jp, table, labels, k, letters, digits, enter, mod, sym, syms, to, gap, sound, fkeys, arrow, back, del };
  }

  function padKeys(platform, layout, symbols) {
    const { os, jp, k, letters, digits, enter, mod, sound, fkeys } = keyMaker(platform, layout, symbols);
    const row0 = [k('Escape', 1.2, { label: 'Esc' }), ...fkeys(), ...sound()];
    const bs = k('Backspace', jp ? 1 : 2, { label: os === 'macos' ? '\u232B' : 'BS' });
    const tab = k('Tab', 1.5, { label: 'Tab' });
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

  // bigKeys returns the rows of the big-key layout (2026-12-24): five rows of BIG_UNITS keys, the letters on one page
  // and the digits, the symbols and the function keys on others, so that a key is half as wide again as in padKeys.
  //   page 'abc' (letters), 'num' (digits and the usual symbols), 'sym' (the other symbols), 'fn' (F1 to F12, the
  //   navigation, input source and sound keys)
  // Every page has the same top row (Esc, Tab, the modifiers, the arrows, Backspace) and Shift, Fn, Space, , . - and
  // Enter at the same places, so a modifier can be combined with any key of any page. Enter is one key over the last two
  // rows, at their right end. Nothing changes its place with the Japanese input (- types the long vowel mark then); the
  // switches to the 12 keys and to the device's keyboard are in the strip above (app.js). Kinds besides those of
  // padKeys: 'page' (page: the one to show; app.js) and 'gap' (no key: a finger there hits the key beside it, near). A
  // symbol is sent as its key on the host's layout, with Shift when it needs it (shift: true).
  const BIG_UNITS = 10;
  const BIG_ENTER = 1.5; // Enter's width: the bottom row is this much shorter
  // All of ASCII's symbols are on the two pages together; , . and - are in the bottom row of every page
  const BIG_NUM = ['-/:;()[]@$', '\'"?!_|'];
  const BIG_SYM = ['#%&*+=^~`\\', '{}<>'];
  function bigKeys(platform, layout, symbols, page) {
    const { os, jp, k, letters, digits, enter, mod, sym, syms, to, gap } = keyMaker(platform, layout, symbols);
    const nav = () => [k('Home', 1, { label: 'Home' }), k('End', 1, { label: 'End' }), k('PageUp', 1, { label: 'PgUp' }),
      k('PageDown', 1, { label: 'PgDn' }), k('Insert', 1, { label: 'Ins' }), k('Delete', 1, { label: os === 'macos' ? '\u2326' : 'Del' })];
    const shift = mod('shift', { w: 1.5 });
    const ent = enter(BIG_ENTER, { tall: BIG_ENTER });
    const mods = MODS[os].filter((m) => m[0] !== 'shift').map((m) => mod(m[0], { w: 1 }));
    const top = [k('Escape', 1, { label: 'Esc' }), k('Tab', 1, { label: 'Tab' }), ...mods,
      k('ArrowLeft', 1, { label: '\u2190' }), k('ArrowDown', 1, { label: '\u2193' }), k('ArrowUp', 1, { label: '\u2191' }), k('ArrowRight', 1, { label: '\u2192' }),
      k('Backspace', 1, { label: os === 'macos' ? '\u232B' : 'BS' })];
    let rows;
    if (page === 'num') {
      rows = [digits(), syms(BIG_NUM[0]), [shift, to('sym', '#+=', 1), ...syms(BIG_NUM[1]), ent]];
    } else if (page === 'sym') {
      // the navigation keys fill the page; the third row repeats what is often typed together with these
      rows = [syms(BIG_SYM[0]), [...syms(BIG_SYM[1]), ...nav()], [shift, to('num', '123', 1), ...syms('-/:_|"'), ent]];
    } else if (page === 'fn') {
      const f = [];
      for (let i = 1; i <= 12; i++) f.push(k('F' + i, 1, { label: 'F' + i }));
      const sound = [k('AudioVolumeMute', 1, { label: '\u{1F507}' }), k('AudioVolumeDown', 1, { label: '\u{1F509}' }),
        k('AudioVolumeUp', 1, { label: '\u{1F50A}' }), k('MediaPlayPause', 1, { label: '\u23EF' })];
      // the input source keys (as in padKeys), over the five units that are left
      let ime;
      if (os === 'macos') ime = [k('Lang2', 2.5, { label: msg('Eisu') }), k('Lang1', 2.5, { label: msg('Kana') })];
      else if (jp) {
        ime = [k('Backquote', 1.25, { label: msg('Han/Zen') }), k('NonConvert', 1.25, { label: msg('Muhenkan') }),
          k('Convert', 1.25, { label: msg('Henkan') }), k('KanaMode', 1.25, { label: msg('Kana') })];
      } else if (os === 'windows') ime = [{ id: 'k-ime', combo: ['AltLeft', 'Backquote'], label: 'Alt+`', w: 5, kind: 'key' }];
      else ime = [{ id: 'k-ime', combo: ['MetaLeft', 'Space'], label: msg('Input source'), w: 5, kind: 'key' }];
      rows = [f.slice(0, 10), [...f.slice(10), ...nav(), sound[0], sound[3]], [shift, ...ime, sound[1], sound[2], ent]];
    } else {
      rows = [letters('QWERTYUIOP'), [gap('k-KeyA'), ...letters('ASDFGHJKL'), gap('k-KeyL')],
        [shift, ...letters('ZXCVBNM'), ent]];
    }
    // The first two keys lead to the pages not shown; the one in use leads back to the letters
    const bottom = [page === 'num' || page === 'sym' ? to('abc', 'ABC', 1) : to('num', '123', 1),
      page === 'fn' ? to('abc', 'ABC', 1) : to('fn', 'Fn', 1), { id: 'ja', label: '\u3042', w: 1, kind: 'ja' },
      k('Comma'), k('Space', 2.5, { label: '' }), k('Period'), { ...sym('-'), id: 'long' }];
    return [top, ...rows, bottom];
  }

  // macKeys returns the rows with the special keys where a Mac's keyboard has them (2027-01-01): Tab left of Q, Control or
  // Caps Lock left of A, Shift left of Z, and at the bottom Fn, the other one of the two, Option, Command and Space. o:
  //   shape   'jp' | 'us': the keyboard drawn (without it, as the host's layout). Only the places of the keys differ: the
  //           labels are always those of the host's layout, and every character the host can type is there
  //   narrow  for a phone held upright: MAC_NARROW_UNITS keys a row, so that the letters stay big. The digits are always
  //           there; the other symbols are on a page
  //   page    'abc' | 'fn' (Fn: as on a Mac the arrows are Home, End, PgUp and PgDn then, and Backspace is Delete) and,
  //           if narrow, 'sym'. The letters and the modifiers never change their place
  //   flat    the four arrows of the wide one beside each other at full height, for low rows. Without it, up and down
  //           are one above the other (part: 'top' and 'bottom'), each half as high
  // Kind 'ja' with want: the Japanese input on (true) or off (false) instead of switched.
  const MAC_NARROW_UNITS = 11;
  const MAC_SYM = ['!@#$%^&*()', '`~=+[]{}\\', '|:;\'"/?', '<>_'];
  function macKeys(platform, layout, symbols, o) {
    const m = keyMaker(platform, layout, symbols);
    const { os, jp, k, letters, digits, enter, mod, syms, to, gap, sound, fkeys, arrow, back, del } = m;
    const jis = (o.shape || (jp ? 'jp' : 'us')) === 'jp';
    const fn = o.page === 'fn';
    const caps = (w) => k('CapsLock', w, { label: os === 'macos' ? '\u21EA' : 'Caps' });
    const ctrl = (w) => mod('ctrl', { w });
    const beside = jis ? ctrl : caps, below = jis ? caps : ctrl; // left of A; in the bottom row
    const ins = (key) => (fn && key.code === 'KeyI' ? k('Insert', key.w, { label: 'Ins' }) : key);
    const nav = (dir, w) => {
      if (!fn) return arrow(dir, w);
      const [code, label] = { Left: ['Home', 'Home'], Right: ['End', 'End'], Up: ['PageUp', 'PgUp'], Down: ['PageDown', 'PgDn'] }[dir];
      return k(code, w, { label });
    };
    const erase = (w) => (fn ? del(w) : back(w));
    // The keys that switch the host's input source, on the Fn page: 2 * w units together
    const ime = (w) => (os === 'macos' ? [k('Lang2', w, { label: msg('Eisu') }), k('Lang1', w, { label: msg('Kana') })]
      : jp && o.narrow ? [k('Backquote', w / 2, { label: msg('Han/Zen') }), k('NonConvert', w / 2, { label: msg('Muhenkan') }),
        k('Convert', w / 2, { label: msg('Henkan') }), k('KanaMode', w / 2, { label: msg('Kana') })]
      : jp ? [k('NonConvert', w * 0.7, { label: msg('Muhenkan') }), k('Convert', w * 0.7, { label: msg('Henkan') }), k('KanaMode', w * 0.6, { label: msg('Kana') })]
        : [{ id: 'k-ime', combo: os === 'windows' ? ['AltLeft', 'Backquote'] : ['MetaLeft', 'Space'],
          label: os === 'windows' ? 'Alt+`' : msg('Input source'), w: 2 * w, kind: 'key' }]);
    if (o.narrow) {
      const sym = o.page === 'sym';
      const s = MAC_SYM.map(syms);
      const top = [k('Escape', 1.5, { label: 'Esc' }), sym ? to('abc', 'ABC', 2) : to('sym', '#+=', 2),
        ...['Left', 'Down', 'Up', 'Right'].map((d) => nav(d, 1.5)), fn ? k('Insert', 1.5, { label: 'Ins' }) : del(1.5)];
      const f = fkeys();
      const [mute, down, up, play] = sound();
      return [top,
        [...(fn ? f.slice(0, 10) : digits()), back(1)],
        [k('Tab', 1, { label: 'Tab' }), ...(sym ? s[0] : fn ? [...f.slice(10), mute, down, up, play, ...ime(2)] : letters('QWERTYUIOP'))],
        [beside(1.5), ...(sym ? s[1] : letters('ASDFGHJKL')), gap(sym ? s[1][8].id : 'k-KeyL')],
        [mod('shift', { w: 2 }), ...(sym ? s[2] : letters('ZXCVBNM')), enter(2)],
        [fn ? to('abc', 'ABC', 1) : to('fn', 'Fn', 1), below(1), mod('alt', { w: 1 }), mod('meta', { w: 1 }), { id: 'ja', label: '\u3042', w: 1, kind: 'ja' },
          // (the Yen key of a Mac's JIS keyboard: its other character, |, is above)
          ...(sym && jp && os === 'macos' ? [k('Space', 2, { label: '' }), k('IntlYen')] : [k('Space', 3, { label: '' })]), ...(sym ? s[3] : [k('Comma'), k('Period'), { ...m.sym('-'), id: 'long' }])]];
    }
    const mac = os === 'macos';
    const yen = jp ? [k('IntlYen')] : [], ro = jp ? [k('IntlRo')] : [];
    // Left of 1: what the host has there. A Mac's JIS keyboard has nothing: the 1 is wider, or the Yen key is there
    const none = jp && mac;
    const nums = digits();
    if (none && jis) nums[0].w = 2;
    const lead = !none ? [k('Backquote', 1, jp ? { label: msg('Han/Zen') } : {})] : jis ? [] : yen;
    const tail = none && !jis ? [] : yen;
    const row1 = [...lead, ...nums, k('Minus'), k('Equal'), ...tail, erase(2 - tail.length)];
    const q = [k('Tab', 1.5, { label: 'Tab' }), ...letters('QWERTYUIOP').map(ins), k('BracketLeft'), k('BracketRight')];
    const a = [beside(1.75), ...letters('ASDFGHJKL'), k('Semicolon'), k('Quote')];
    const row2 = jis ? [...q, enter(1.5, { tall: 1.25 })] : [...q, k('Backslash', 1.5)];
    const row3 = jis ? [...a, k('Backslash')] : [...a, enter(2.25)];
    const row4 = [mod('shift', { w: 2.25 }), ...letters('ZXCVBNM'), k('Comma'), k('Period'), k('Slash'), ...ro, mod('shift', { w: 2.75 - ro.length, right: true })];
    const arrows = o.flat ? ['Left', 'Down', 'Up', 'Right'].map((d) => nav(d, 1))
      : [nav('Left', 1), { ...nav('Up', 1), part: 'top' }, { ...nav('Down', 1), part: 'bottom' }, nav('Right', 1)];
    const left = [fn ? to('abc', 'ABC', 1.25) : to('fn', 'Fn', 1.25), below(1.25), mod('alt', { w: 1.25 }), mod('meta', { w: 1.25 })];
    // Beside Space, the keys of a JIS keyboard for the Japanese input; Eisu and Kana of the host itself, if it is a Mac
    let near = [];
    if (fn) near = ime(1.25);
    else if (jis && !mac) near = [{ id: 'eisu', label: msg('Eisu'), w: 1.25, kind: 'ja', want: false }, { id: 'ja', label: msg('Kana'), w: 1.25, kind: 'ja', want: true }];
    else if (jis) near = ime(1.25);
    const ja = jis && !mac && !fn ? [] : [{ id: 'ja', label: '\u3042', w: 1.25, kind: 'ja' }];
    // (the Fn page of a host without the two keys has one key as wide as both)
    const width = (ks) => ks.reduce((t, x) => t + x.w, 0);
    const space = k('Space', PAD_UNITS - width(left) - width(near) - width(ja) - (o.flat ? 4 : 3), { label: '' });
    const row5 = [...left, ...near.slice(0, 1), space, ...near.slice(1), ...ja, ...arrows];
    return [[k('Escape', 1.2, { label: 'Esc' }), ...fkeys(), ...sound()], row1, row2, row3, row4, row5];
  }

  // ---- What the special keys do (2027-01-01) ----
  // A key map says for each of the places KEY_PLACES what the key there does, one of KEY_ACTS; it is kept for each OS of
  // a host. Labels follow it. The keys of NEEDED cannot get lost: cleanKeyMap gives the plain map for one that has lost
  // some (or that is broken), and setKeyPlace moves them.
  const KEY_PLACES = ['caps', 'ctrl', 'alt', 'meta', 'esc', 'tab'];
  const KEY_ACTS = [...KEY_PLACES, 'none'];
  const NEEDED = ['ctrl', 'alt', 'meta', 'esc', 'tab'];
  const plainKeyMap = () => Object.fromEntries(KEY_PLACES.map((p) => [p, p]));
  function cleanKeyMap(v) {
    const plain = plainKeyMap();
    if (!v || typeof v !== 'object') return plain;
    const out = {};
    for (const p of KEY_PLACES) {
      if (!Object.hasOwn(v, p) || !KEY_ACTS.includes(v[p])) return plain;
      out[p] = v[p];
    }
    const has = Object.values(out);
    return NEEDED.every((n) => has.includes(n)) ? out : plain;
  }
  // setKeyPlace: the key at place does act now. If what it did before is needed and nowhere else, another key that did
  // act does that instead (the two are swapped); if there is none, a key that is not needed takes it, Caps Lock's first.
  // Returns the new map; null: no such place or act
  function setKeyPlace(map, place, act) {
    const out = { ...cleanKeyMap(map) };
    if (!KEY_PLACES.includes(place) || !KEY_ACTS.includes(act)) return null;
    const was = out[place];
    if (was === act) return out;
    const twin = KEY_PLACES.find((p) => p !== place && out[p] === act);
    out[place] = act;
    if (NEEDED.includes(was) && !Object.values(out).includes(was)) {
      // (there are more places than needed keys: one is always free, or does what another one does too)
      const spare = (p) => p !== place && (!NEEDED.includes(out[p]) || KEY_PLACES.some((q) => q !== p && out[q] === out[p]));
      out[twin || KEY_PLACES.find(spare)] = was;
    }
    return out;
  }
  const placeOf = (k) => (k.kind === 'mod' ? (k.mod === 'shift' ? null : k.mod) : { CapsLock: 'caps', Escape: 'esc', Tab: 'tab' }[k.code] || null);
  // keyMapFor is the part of the map that these rows can have. Rows without a Caps Lock key (padKeys, bigKeys) would miss
  // a needed key that is at its place only: that key keeps its own place there. The rest of the map stays
  function keyMapFor(rows, map) {
    const m = { ...cleanKeyMap(map) };
    const here = new Set(rows.flat().map(placeOf).filter(Boolean));
    for (;;) { // (ends: a place gets its own key back once at most)
      const lost = NEEDED.find((n) => here.has(n) && m[n] !== n && ![...here].some((p) => m[p] === n));
      if (!lost) return m;
      m[lost] = lost;
    }
  }
  // mapKeys changes the keys of rows as the map says, as far as they can have it (keyMapFor)
  function mapKeys(rows, map, platform) {
    const m = keyMapFor(rows, map);
    if (KEY_PLACES.every((p) => m[p] === p)) return rows;
    const os = osOf(platform);
    const make = (act, k) => {
      const base = { w: k.w, place: placeOf(k), id: `${k.id}@${act}` }; // two keys may do the same
      const md = MODS[os].find((x) => x[0] === act);
      if (md) return { ...base, mod: act, code: md[1], label: md[2], kind: 'mod' };
      if (act === 'none') return { ...base, label: '', kind: 'none' };
      const [code, label] = { caps: ['CapsLock', os === 'macos' ? '\u21EA' : 'Caps'], esc: ['Escape', 'Esc'], tab: ['Tab', 'Tab'] }[act];
      return { ...base, code, label, shiftLabel: undefined, kind: 'key', repeat: REPEAT_CODES.has(code) };
    };
    return rows.map((row) => row.map((k) => { const p = placeOf(k); return p && m[p] !== p ? make(m[p], k) : k; }));
  }

  // tallKeyPath is the outline (an SVG path) of a key over two rows, a box of w x h px whose bottom left is cut out: the
  // cut is notch px wide and starts h1 px from the top. r: the radius of the corners; inset: this far inside the outline
  // (the border's inner edge). A narrow notch has smaller corners, so that its two fit into it; none (0): a plain box
  function tallKeyPath(w, h, h1, notch, r, inset) {
    const d = inset || 0;
    if (!(notch > 0)) {
      const c = Math.max(0, r - d), R = w - d, B = h - d;
      const m = (v) => String(Math.round(v * 100) / 100);
      const a = (x, y) => `A${m(c)} ${m(c)} 0 0 1 ${m(x)} ${m(y)}`;
      return `M${m(d + c)} ${m(d)}H${m(R - c)}${a(R, d + c)}V${m(B - c)}${a(R - c, B)}H${m(d + c)}${a(d, B - c)}V${m(d + c)}${a(d + c, d)}Z`;
    }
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
  // A page key (kind 'page', bigKeys) also tells where it was touched and lifted (x, y with 'press' and 'key'), and
  // { t: 'cancel', key } when its finger was taken away.
  // opts.face says whether the keys are the trackpad too (2026-12-28):
  //   'apart' (without it)  no
  //   'space'  while Space is held (it does not repeat then): { t: 'pad', on }; the finger that holds it moves the pointer
  //            ({ t: 'slide', dx, dy }), any other finger is handed over ('gesture')
  //   'slide'  a finger that slides off its key is handed over ('gesture' with slid), and its key is not sent. Right after
  //            another key, and in its first moment, it has to go further: that is typing, and the finger slipped. Held LONG_MS before
  //            ({ t: 'hold', key }), it drags after the longer way ('gesture' with drag too). A modifier under another finger does nothing then
  //            (it is neither sent alone nor on for the next key)
  // A finger that went down with fixed (a mouse on the keys) never slides.
  const HOLD_SLOP = 6, SLIDE_PX = 16, TYPING_SLIDE_PX = 28; // CSS px
  const TYPING_MS = 300, SLIDE_MIN_MS = 100;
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
    const rested = (p, fn, ms) => pressTimer((timer) => { p.timer = timer; }, fn, opts.clock || now, ms, setTimer);
    const dirOf = opts.dirOf || (() => 'c');
    const face = opts.face || (() => 'apart');
    let typed = -Infinity; // when the last key was sent
    // slides: may this finger leave its key to move the pointer?
    const slides = (p) => face() === 'slide' && !p.fixed && !(p.key && (p.key.flick || p.key.kind === 'page'));
    function down(id, key, x, y, fixed) {
      const t = now();
      const p = { key, t, timer: null, done: false, fixed: !!fixed, held: false, x0: x || 0, y0: y || 0, dir: 'c', size: null, path: null, swiping: false,
        x: x || 0, y: y || 0, holding: false, slid: false };
      for (const h of touches.values()) {
        if (!h.holding) continue;
        h.x0 = h.x; h.y0 = h.y; h.slid = false; // it may tremble while the other finger taps
        emit({ t: 'gesture', ids: [id] });
        return;
      }
      for (const q of touches.values()) endSwipe(q, t);
      if (key && touches.size === 0 && opts.swipe) p.size = opts.swipe(key);
      if (p.size) p.path = [{ x: p.x0, y: p.y0 }];
      touches.set(id, p);
      if (key) emit(key.kind === 'page' ? { t: 'press', key, on: true, x: p.x0, y: p.y0 } : { t: 'press', key, on: true });
      // three or more fingers that all touched within GESTURE_MS: a gesture
      const live = [...touches.entries()].filter(([, q]) => !q.done);
      if (live.length >= 3 && t - Math.min(...live.map(([, q]) => q.t)) <= GESTURE_MS) {
        // (the caller does not report their lift here: forgotten now, or no finger would be alone again)
        for (const [i, q] of live) { stop(q); touches.delete(i); if (q.key) emit({ t: 'press', key: q.key, on: false }); }
        emit({ t: 'gesture', ids: live.map(([i]) => i) });
        return;
      }
      if (!key) return;
      if (key.code === 'Space' && !key.flick && face() === 'space') {
        rested(p, () => {
          p.timer = null;
          if (face() !== 'space') return; // a password field came meanwhile: a space when it lifts
          p.done = true; p.holding = true; p.x0 = p.x; p.y0 = p.y;
          emit({ t: 'press', key, on: false });
          emit({ t: 'pad', on: true });
        }, REPEAT_DELAY_MS);
      } else if (key.repeat) {
        // (the timer first: what emit calls may reset the pad)
        const again = () => { typed = now(); p.timer = setTimer(again, REPEAT_MS); emit({ t: 'repeat', key }); };
        rested(p, () => { p.repeated = true; again(); }, REPEAT_DELAY_MS);
      } else if (key.kind === 'mod') {
        rested(p, () => { p.timer = null; p.done = true; emit({ t: 'alone', key }); }, LONG_MS);
      } else if (slides(p)) {
        rested(p, () => { p.timer = null; p.held = true; emit({ t: 'hold', key }); }, LONG_MS);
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
      if (p.holding) { emit({ t: 'pad', on: false }); return; }
      if (p.swiping) {
        if (now() - p.t >= SWIPE_MIN_MS) { emit({ t: 'swipe', phase: 'end', key: p.key, path: p.path }); return; }
        emit({ t: 'swipe', phase: 'cancel', key: p.key });
        emit({ t: 'key', key: p.key });
        return;
      }
      if (p.key) emit({ t: 'press', key: p.key, on: false });
      if (p.done || p.repeated || !p.key) return;
      if (p.key.kind === 'mod' && now() - p.t >= LONG_MS) { emit({ t: 'alone', key: p.key }); return; } // the page was busy
      typed = now();
      if (p.key.kind === 'page') { emit({ t: 'key', key: p.key, x, y }); return; } // where it lifted: a slide (app.js)
      emit(p.key.flick ? { t: 'key', key: p.key, dir: p.dir } : { t: 'key', key: p.key });
    }
    function move(id, x, y) {
      const p = touches.get(id);
      if (p && p.holding) {
        const dx = x - p.x, dy = y - p.y;
        p.x = x; p.y = y;
        if (p.slid) emit({ t: 'slide', dx, dy });
        else p.slid = Math.hypot(x - p.x0, y - p.y0) > HOLD_SLOP;
        return;
      }
      if (p) { p.x = x; p.y = y; }
      if (p && !p.done && !p.repeated && slides(p)) {
        const far = Math.hypot(x - p.x0, y - p.y0);
        const typing = p.t - typed < TYPING_MS || now() - p.t < SLIDE_MIN_MS;
        const held = p.held && now() - p.t >= LONG_MS; // (a busy page can hear of an early slide after its timer)
        if (far < (typing || held ? TYPING_SLIDE_PX : SLIDE_PX)) return;
        stop(p);
        touches.delete(id);
        for (const q of touches.values()) if (q.key && q.key.kind === 'mod') { stop(q); q.done = true; }
        if (p.key) emit({ t: 'press', key: p.key, on: false });
        emit(held ? { t: 'gesture', ids: [id], slid: true, drag: true } : { t: 'gesture', ids: [id], slid: true });
        return;
      }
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
      if (p.holding) emit({ t: 'pad', on: false });
      else if (p.swiping) emit({ t: 'swipe', phase: 'cancel', key: p.key });
      else if (p.key) emit({ t: 'press', key: p.key, on: false });
      if (p.key && p.key.kind === 'page') emit({ t: 'cancel', key: p.key });
    }
    function reset() { for (const id of [...touches.keys()]) cancel(id); }
    // redrawn: the keys were drawn again, perhaps others. same(key, id) says whether this key is still under that finger
    // (and shows it pressed). One that is not does not repeat any more: what the finger is on now says something else
    function redrawn(same) {
      for (const [id, p] of touches) {
        if (p.key && !p.done && !p.swiping && !same(p.key, id) && p.key.repeat && !p.key.flick) stop(p);
      }
    }
    return { down, move, up, cancel, reset, redrawn, size: () => touches.size };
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

  const api = { DOUBLE_MS, LONG_MS, LATE_MS, pressTimer, MOD_BITS, GESTURE_MS, REPEAT_DELAY_MS, REPEAT_MS,
    SWIPE_START, SWIPE_MIN_PX, SWIPE_MIN_MS, osOf, keySet, createMods, charKey,
    PAD_UNITS, padKeys, BIG_UNITS, bigKeys, MAC_NARROW_UNITS, macKeys, KEY_PLACES, KEY_ACTS, plainKeyMap, cleanKeyMap, setKeyPlace, keyMapFor, mapKeys, tallKeyPath, createKeyPad, swipeKeys, notices };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2SoftKeys = api;
})(typeof window !== 'undefined' ? window : this);
