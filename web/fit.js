// The computer's screen in the shape of this device's (docs/ARCHITECTURE.md "The size of the screen"). Only for a computer
// that shares a virtual screen; off until switched on here.
(() => {
  'use strict';

  const MODES = ['off', 'large', 'normal', 'small']; // the size of the computer's text on this device
  const TEXT = { large: 1.25, normal: 1, small: 0.8 };
  const MIN = 320, MAX = 3840, MAX_PIXELS = 3840 * 2160; // as in ipc.IsScreenSize

  // sizeFor returns the size {w, h} to ask for so that the screen fills an area of width x height CSS pixels.
  // A device that is held close shows the computer's text smaller than the computer would: 2/3 on a phone, 4/5 on a
  // small tablet. (1280 x 720 on a phone held sideways, as without this setting, is 2/3 as well.)
  function sizeFor(width, height, mode) {
    if (!(width > 0) || !(height > 0) || !TEXT[mode]) return null;
    const side = Math.min(width, height);
    let k = (side < 600 ? 1.5 : side < 900 ? 1.25 : 1) / TEXT[mode];
    k = Math.max(k, MIN / side);
    k = Math.min(k, MAX / Math.max(width, height), Math.sqrt(MAX_PIXELS / (width * height)));
    // A width that is a multiple of 32 lets the computer's graphics card do the color conversion (helper-linux)
    const w = Math.max(MIN, Math.floor(width * k / 32 + 1e-6) * 32);
    const h = Math.max(MIN, Math.floor(w * height / width / 2 + 1e-6) * 2);
    if (h > MAX) return null; // a strip that no computer screen has
    return { w, h };
  }

  // differs reports whether the device's area changed enough to change the screen: turned, unfolded, another window
  // size. Not when the browser's bars come and go, and not when only the height shrinks while typing (a keyboard).
  function differs(from, to, typing) {
    if (!from || !to) return from !== to;
    const part = (a, b) => Math.abs(a - b) / Math.max(a, b);
    if (part(from.w, to.w) >= 0.05) return true;
    return !typing && part(from.h, to.h) >= 0.15;
  }

  // create({ select, row, area, typing, send, log })
  //   select: the choice; row: shown when the computer can do it; area(): the {w, h} to fill; typing(): a keyboard may be up
  //   held(): the page is zoomed, and its size says nothing about the device. Nothing is asked for then
  //   send(w, h): asks the gateway (set_screen; 0, 0: the usual size) and returns whether it could be sent
  function create(o) {
    const KEY = 'y2-remote.fit';
    let mode = 'off';
    try { mode = localStorage.getItem(KEY) || 'off'; } catch { /* private mode */ }
    if (!MODES.includes(mode)) mode = 'off';
    let used = null;  // the area that the size last asked for was made for (null: the usual size)
    let known = false; // the computer can do it, on this connection
    let timer = 0;
    let last = null;  // the area when the page was not zoomed
    let due = false;  // another size was chosen, and could not be asked for yet (a zoomed page, or while connecting)
    o.select.value = mode;

    const held = () => !!o.held && o.held();
    const area = () => {
      if (!held()) last = o.area();
      return mode === 'off' ? null : last;
    };
    const size = (a) => (a && sizeFor(a.w, a.h, mode)) || { w: 0, h: 0 };

    function update(force) {
      due = due || force;
      if (held() && mode !== 'off') return; // changed() comes again afterwards
      const a = area();
      if (!known || (!due && !differs(used, a, o.typing()))) return;
      const s = size(a);
      if (o.send(s.w, s.h)) {
        due = false;
        used = a;
        o.log(`${s.w}x${s.h}`);
      }
    }

    o.select.addEventListener('change', () => {
      mode = MODES.includes(o.select.value) ? o.select.value : 'off';
      try { localStorage.setItem(KEY, mode); } catch { /* kept in memory only */ }
      o.select.blur(); // the keys go to the computer again
      update(true);
    });

    return {
      // query is the part of the /ws address that asks for the size from the start ('' for the usual size; also in a page
      // that was zoomed when it was loaded, until it is not)
      query() {
        known = due = false;
        used = area();
        const s = size(used);
        return s.w ? `screen=${s.w}x${s.h}` : '';
      },
      available(yes) {
        o.row.hidden = !yes;
        if (yes && !known) {
          known = true;
          update(false); // turned while connecting
        }
        known = yes;
      },
      // changed: the window has another size. Turning a phone gives several in a row
      changed() {
        clearTimeout(timer);
        timer = setTimeout(() => update(false), 400);
      },
    };
  }

  const api = { MODES, sizeFor, differs, create };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else window.Y2Fit = api;
})();
