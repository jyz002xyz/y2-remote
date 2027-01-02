// The touch bar over the own keyboard (2027-01-01): what it shows and when it takes a finger. The rules only (unit tests
// in web/test/touchbar.test.js); app.js draws it and sends. window.Y2TouchBar, or module.exports.
//
// It shows, the first that applies:
//   'fn'     F1 to F12, while the Fn page of the keys is shown (the keys themselves have no row for them then)
//   'rest'   nothing to press: a password field, the lock screen, or a screen of which nothing is known
//   'click'  the two mouse buttons, from a slide on the keys until they are no longer needed (as below the keys)
//   'pad'    a trackpad with the two mouse buttons, where there is none below the keys and a slide on them does nothing:
//            in place of 'rest', and while the key input field has the focus
//   'words'  the candidates of the Japanese input or the suggested words (drawn by app.js)
//   'blank'  nothing for a moment after the words have gone: the next finger may still be meant for them
//   'idle'   the items that the person chose; after something was selected, copy, paste and cut first
// Whenever other things come under the finger, the bar takes no touch for a moment (dead), and a finger that is down then
// presses nothing (app.js).
(function (root) {
  'use strict';

  const msg = (key, vars) => ({ key, vars: vars || null });

  const BLANK_JA_MS = 500, BLANK_EN_MS = 1200; // English words go while one is still typing; the next ones follow
  const DEAD_MS = 400;
  const LEAVE_PX = 10;  // a finger this far outside of what it pressed presses nothing
  const STEP_PX = 14;   // sliding on the volume: one step of the host's for each

  // The items that can be chosen, in the order of the groups. keys: what is pressed on each OS. Copy is not Ctrl+C: in a
  // terminal window that ends the program. Ctrl+Z stops it there, so Undo is not among the default ones
  const C = { linux: 'ControlLeft', windows: 'ControlLeft', macos: 'MetaLeft' };
  const all = (f) => ({ linux: f('linux'), windows: f('windows'), macos: f('macos') });
  const ITEMS = [
    { id: 'copy', group: 'clip', name: msg('Copy'), keys: { linux: ['ControlLeft', 'Insert'], windows: ['ControlLeft', 'Insert'], macos: ['MetaLeft', 'KeyC'] } },
    { id: 'cut', group: 'clip', name: msg('Cut'), keys: all((o) => [C[o], 'KeyX']) },
    { id: 'paste', group: 'clip', name: msg('Paste'), keys: all((o) => [C[o], 'KeyV']) },
    { id: 'undo', group: 'edit', name: msg('Undo'), keys: all((o) => [C[o], 'KeyZ']) },
    { id: 'redo', group: 'edit', name: msg('Redo'), keys: { linux: ['ControlLeft', 'ShiftLeft', 'KeyZ'], windows: ['ControlLeft', 'KeyY'], macos: ['MetaLeft', 'ShiftLeft', 'KeyZ'] } },
    { id: 'find', group: 'edit', name: msg('Find'), keys: all((o) => [C[o], 'KeyF']) },
    // The host's own switcher and overview, by their shortcuts: no list of what is open comes to this page
    { id: 'switch', group: 'apps', name: msg('Previous app'), keys: { linux: ['MetaLeft', 'Tab'], windows: ['AltLeft', 'Tab'], macos: ['MetaLeft', 'Tab'] } },
    { id: 'overview', group: 'apps', name: msg('All windows'), keys: { linux: ['MetaLeft'], windows: ['MetaLeft', 'Tab'], macos: ['ControlLeft', 'ArrowUp'] } },
    { id: 'play', group: 'sound', name: msg('Play or pause on the host'), keys: all(() => ['MediaPlayPause']) },
    { id: 'volume', group: 'sound', name: msg('Volume of the host'), slide: ['AudioVolumeDown', 'AudioVolumeUp'] },
    { id: 'mute', group: 'sound', name: msg('Mute the host'), keys: all(() => ['AudioVolumeMute']) },
  ];
  const IDS = ITEMS.map((i) => i.id);
  const byId = (id) => ITEMS.find((i) => i.id === id);
  const DEFAULT = ['copy', 'paste', 'switch', 'overview', 'play', 'volume'];
  const SELECTED = ['copy', 'paste', 'cut']; // (the first two stay where they are in the default ones)
  const NOT_ON = { macos: ['play'] }; // the helper there has no way to press it

  // clean returns the chosen items kept on the device, in their order: known ones, each once. Anything else, and a list
  // of which nothing is known (from another version): the default
  function clean(v) {
    if (!Array.isArray(v) || v.some((x) => typeof x !== 'string')) return [...DEFAULT];
    const known = [...new Set(v)].filter((x) => IDS.includes(x));
    return v.length && !known.length ? [...DEFAULT] : known;
  }
  // toggle puts an item at the end of its group's neighbours or takes it out; move brings it one place forward
  function toggle(list, id) {
    if (!IDS.includes(id)) return [...list];
    if (list.includes(id)) return list.filter((x) => x !== id);
    const at = list.findLastIndex((x) => byId(x).group === byId(id).group);
    return at < 0 ? [...list, id] : [...list.slice(0, at + 1), id, ...list.slice(at + 1)];
  }
  function move(list, id) {
    const i = list.indexOf(id);
    if (i < 1) return [...list];
    return [...list.slice(0, i - 1), id, list[i - 1], ...list.slice(i + 1)];
  }

  // kindOf: what the bar is for now. s: { scene, fn, click, words, pad (there is no trackpad below the keys), field (the key
  // input field has the focus), off (the person switched the bar off: it is there for the pointer only, and the strip is
  // that of the words otherwise) }
  // (the buttons after a slide are also the way back to typing: before the F keys, but for one that is held down, fkey)
  function kindOf(s) {
    if (s.pad && s.click && s.scene === 'normal' && !s.fkey) return 'click';
    if (s.fn) return 'fn';
    if (s.pad && s.click) return 'click';
    if (s.scene !== 'normal') return s.pad ? 'pad' : 'rest';
    if (s.click) return 'click';
    if (s.words) return s.off ? 'off' : 'words';
    if (s.pad && s.field) return 'pad';
    return s.off ? 'off' : 'idle';
  }

  // idleItems: s: { chosen, selected (something was probably just selected), apps (the host lets this page switch apps),
  // own (the person's own buttons: [{ codes, name }]), os }. Returns [{ id, group }], the own ones { id: 'own-N', own: N }
  function idleItems(s) {
    const chosen = s.chosen.filter((id) => (s.apps || byId(id).group !== 'apps') && !(NOT_ON[s.os] || []).includes(id));
    const first = s.selected ? SELECTED : [];
    return [...[...first, ...chosen.filter((id) => !first.includes(id))].map((id) => ({ id, group: byId(id).group })),
      ...(s.own || []).map((_, n) => ({ id: 'own-' + n, group: 'own', own: n }))];
  }

  // createFlow follows the kinds over time. set(kind, lang) is told what the bar is for now (kindOf; lang 'ja' | 'en': of
  // the words); state() says what to show: { kind, dead, next }: dead: it takes no finger; next: in how many ms to ask
  // again (0: nothing will change by itself). touch(): other items came under the finger although the kind is the same.
  // The page can be busy just when the host changes its screen: the time in which no finger is taken counts from when the
  // new items could be seen, opts.drawn(fn) (then opts.changed() is called), and to when the finger came down: a handler
  // asks state(at) with the time of its touch, state() is for the drawing of the bar
  function createFlow(opts) {
    const now = opts.now, drawn = opts.drawn || ((fn) => fn());
    let kind = null, blankTill = null, deadTill = -Infinity, lang = 'en', last = 0;
    const fresh = () => {
      const n = ++last;
      deadTill = Infinity;
      drawn(() => {
        if (n !== last) return; // others came meanwhile
        deadTill = now() + DEAD_MS;
        if (opts.changed) opts.changed();
      });
    };
    return {
      set(k, l) {
        if (k === kind) { if (k === 'words' && l) lang = l; return; }
        const was = kind, blank = blankTill !== null;
        kind = k;
        blankTill = null;
        if (was === null) { if (l) lang = l; return; }
        if (was === 'words' && k === 'idle') {
          blankTill = now() + (lang === 'ja' ? BLANK_JA_MS : BLANK_EN_MS);
          last++;
        } else if (blank && k === 'words') {
          last++;
          deadTill = -Infinity; // the words again, where the finger expects them
        } else {
          fresh();
        }
        if (l) lang = l;
      },
      touch() { fresh(); },
      state(at) {
        const t = now();
        if (blankTill !== null) {
          // (a finger before the items were drawn: there is nothing yet)
          if (t < blankTill || at !== undefined) return { kind: 'blank', dead: true, next: Math.max(0, blankTill - t) };
          blankTill = null;
          fresh();
        }
        const dead = (at === undefined ? t : at) < deadTill;
        return { kind, dead, next: dead && deadTill < Infinity ? Math.max(0, deadTill - t) : 0 };
      },
    };
  }

  // createSlide turns a finger on the volume into steps of the host's: move(x) returns how many (negative: down)
  function createSlide(x0) {
    let done = 0, moved = false; // moved: also when it came back to where it began
    return { move(x) { const n = Math.trunc((x - x0) / STEP_PX) - done; done += n; moved ||= n !== 0; return n; }, moved: () => moved };
  }

  // selects: does this key (with these modifiers on) probably select something on the host? Only a guess, for the order of
  // the items: the host does not say what is selected
  const MOVES = ['ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown', 'Home', 'End', 'PageUp', 'PageDown'];
  function selects(code, mods, os) {
    if (code === 'KeyA') return mods.length === 1 && mods[0] === (os === 'macos' ? 'meta' : 'ctrl');
    return MOVES.includes(code) && mods.includes('shift');
  }

  const api = { ITEMS, IDS, DEFAULT, BLANK_JA_MS, BLANK_EN_MS, DEAD_MS, LEAVE_PX, STEP_PX, byId, clean, toggle, move, kindOf, idleItems, createFlow, createSlide, selects };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2TouchBar = api;
})(typeof window !== 'undefined' ? window : this);
