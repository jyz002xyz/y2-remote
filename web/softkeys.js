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
    try { return charToKey(chars[0], layout); } catch (_) { return null; }
  }

  // Notices
  const notices = {
    notCombinable: () => msg('This character cannot be combined with a modifier key'),
    composing: () => msg('Use modifier keys with the English keyboard'),
  };

  const api = { DOUBLE_MS, LONG_MS, MOD_BITS, osOf, keySet, createMods, charKey, notices };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2SoftKeys = api;
})(typeof window !== 'undefined' ? window : this);
