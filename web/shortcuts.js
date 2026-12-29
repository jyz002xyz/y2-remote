// Shortcut buttons made by the person (2026-12-28; "Buttons…" in the Settings tab): each sends one key with modifiers,
// as the key row does. One set for each OS of a host, kept on the device; none until one is made. A button is
// { codes: [modifiers..., key], name }. Shortcuts that end something (close, log out) are sent like the others: it is the
// person who presses, and the host asks where it always asks.
//
// The rules only (unit tests in web/test/shortcuts.test.js); app.js draws and sends. window.Y2Shortcuts, or module.exports.
(function (root) {
  'use strict';

  const msg = (key, vars) => ({ key, vars: vars || null });

  const MAX = 8;       // for each OS
  const NAME_MAX = 16; // characters
  const OSES = ['linux', 'windows', 'macos'];
  const MOD_CODES = ['ControlLeft', 'MetaLeft', 'AltLeft', 'ShiftLeft']; // the order they are pressed in
  const LABELS = {
    Enter: 'Enter', Escape: 'Esc', Tab: 'Tab', Space: 'Space', Backspace: 'Backspace', Delete: 'Del', Insert: 'Ins',
    Home: 'Home', End: 'End', PageUp: 'PgUp', PageDown: 'PgDn', PrintScreen: 'PrtSc',
    ArrowLeft: '\u2190', ArrowUp: '\u2191', ArrowDown: '\u2193', ArrowRight: '\u2192',
  };
  // The keys that can be chosen: those that are the same on every layout, or named by their letter
  const KEYS = [
    ...[...'ABCDEFGHIJKLMNOPQRSTUVWXYZ'].map((c) => 'Key' + c), ...[...'0123456789'].map((c) => 'Digit' + c),
    ...Object.keys(LABELS), ...Array.from({ length: 12 }, (_, i) => 'F' + (i + 1)),
  ];

  function keyLabel(code) { return LABELS[code] || code.replace(/^(Key|Digit)/, ''); }

  // label is "Ctrl+Alt+T". mods: the names of the modifiers on this OS ({ code, label }, Y2SoftKeys.keySet)
  function label(codes, mods) {
    const name = (c) => { const m = mods.find((x) => x.code === c); return m ? m.label : keyLabel(c); };
    return codes.map(name).join('+');
  }

  // make builds the codes from the modifiers chosen and the key ('' : the modifiers alone), or null
  function make(chosen, code) {
    const mods = MOD_CODES.filter((c) => chosen.includes(c));
    if (code === '') return mods.length ? mods : null;
    return KEYS.includes(code) ? [...mods, code] : null;
  }

  function cleanName(s) {
    // eslint-disable-next-line no-control-regex
    return typeof s === 'string' ? Array.from(s.replace(/[\u0000-\u001f\u007f]/g, ' ').trim()).slice(0, NAME_MAX).join('') : '';
  }

  // clean returns the buttons in v that are valid, by OS: what is kept on the device may be from another version
  function clean(v) {
    const out = {};
    for (const os of OSES) {
      const list = v && typeof v === 'object' && Object.hasOwn(v, os) && Array.isArray(v[os]) ? v[os] : [];
      out[os] = [];
      for (const b of list) {
        if (out[os].length >= MAX || !b || !Array.isArray(b.codes) || !b.codes.length) continue;
        const last = b.codes[b.codes.length - 1];
        const alone = MOD_CODES.includes(last);
        const codes = make(alone ? b.codes : b.codes.slice(0, -1), alone ? '' : last);
        if (!codes || codes.length !== b.codes.length) continue;
        out[os].push({ codes, name: cleanName(b.name) });
      }
    }
    return out;
  }

  // Examples to start from: public shortcuts of each OS
  const C = 'ControlLeft', M = 'MetaLeft', A = 'AltLeft', S = 'ShiftLeft';
  const EXAMPLES = {
    linux: [
      [msg('Copy'), [C, 'KeyC']], [msg('Paste'), [C, 'KeyV']], [msg('Undo'), [C, 'KeyZ']], [msg('Close the window'), [A, 'F4']],
      [msg('Next window'), [A, 'Tab']], [msg('Screenshot'), ['PrintScreen']], [msg('Lock the screen'), [M, 'KeyL']],
      [msg('Log out of the host'), [C, A, 'Delete']],
    ],
    windows: [
      [msg('Copy'), [C, 'KeyC']], [msg('Paste'), [C, 'KeyV']], [msg('Undo'), [C, 'KeyZ']], [msg('Close the window'), [A, 'F4']],
      [msg('Next window'), [A, 'Tab']], [msg('Screenshot'), [M, S, 'KeyS']], [msg('Show the desktop'), [M, 'KeyD']],
      [msg('Task Manager'), [C, S, 'Escape']],
    ],
    macos: [
      [msg('Copy'), [M, 'KeyC']], [msg('Paste'), [M, 'KeyV']], [msg('Undo'), [M, 'KeyZ']], [msg('Close the window'), [M, 'KeyW']],
      [msg('Next app'), [M, 'Tab']], [msg('Screenshot'), [M, S, 'Digit3']], [msg('Lock the screen'), [C, M, 'KeyQ']],
      [msg('Log out of the host'), [M, S, 'KeyQ']],
    ],
  };

  const api = { MAX, NAME_MAX, MOD_CODES, KEYS, EXAMPLES, keyLabel, label, make, cleanName, clean };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Shortcuts = api;
})(typeof window !== 'undefined' ? window : this);
