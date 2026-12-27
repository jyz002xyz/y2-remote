// The own keyboard that comes and goes by itself (2026-12-28; the switch "Open by itself" in the Settings tab, off by
// default). The host says when a text field has the focus (text_field; Linux, IBus). Only the own keyboard: iOS opens
// its keyboard only during a tap, and the host's answer comes after it.
//
// It should not get in the way, so:
//   - it opens only soon after a tap or a click of this person, not when a window takes the focus by itself
//   - a tap while a field has the focus already opens it too, if the field still has it a moment later (STAY_MS)
//   - it closes only what it opened itself,and only when no field got the focus for a moment (HIDE_MS)
//   - closed by hand, it stays closed until another field gets the focus
//   - a physical keyboard in use closes it and keeps it closed, until the keyboard is opened by hand
//
// The decisions only (unit tests in web/test/autokbd.test.js); app.js opens and closes. window.Y2AutoKbd, or module.exports.
(function (root) {
  'use strict';

  const ASK_MS = 1500; // a field that gets the focus later than this after a tap has another reason
  const HIDE_MS = 700;
  const STAY_MS = 800; // the host needs up to about 0.6 seconds to say that a password field lost the focus
  const TYPED_MS = 2000; // not closed under the fingers: this long after the last key on it

  // create({ show, hide, isOpen, now, setTimer, clearTimer }): show() the own keyboard (false: no room for it) and
  // hide() it; isOpen(): this or the device's keyboard is open
  function create(o) {
    const now = o.now || (() => Date.now());
    const setTimer = o.setTimer || ((fn, ms) => setTimeout(fn, ms));
    const clearTimer = o.clearTimer || ((id) => clearTimeout(id));
    let on = false;       // the switch
    let field = false;    // a text field of the host has the focus
    let tapped = -Infinity;
    let mine = false;     // opened by this
    let closed = false;   // closed by hand in this field
    let physical = false; // a physical keyboard is in use
    let timer = null;

    let typed = -Infinity;

    function leave(ms) {
      timer = setTimer(() => {
        timer = null;
        const more = typed + TYPED_MS - now();
        if (more > 0) leave(more);
        else { mine = false; o.hide(); }
      }, ms);
    }
    function open() { if (!closed && !physical && !o.isOpen()) mine = o.show() !== false; }
    function stop() { if (timer !== null) { clearTimer(timer); timer = null; } }
    function forget() { stop(); field = mine = closed = physical = false; tapped = -Infinity; }

    return {
      // the switch, and whether the host can say it
      enable(v) { if (v !== on) { on = v; forget(); } },
      // a tap or a click was sent to the host
      tap() {
        tapped = now();
        if (!on || !field || mine) return;
        stop();
        timer = setTimer(() => { timer = null; open(); }, STAY_MS);
      },
      field(v) {
        if (!on) return;
        field = v;
        stop();
        if (!v) {
          closed = false;
          if (mine) leave(HIDE_MS);
        } else if (now() - tapped <= ASK_MS) {
          open();
        }
      },
      // a finger on the own keyboard
      typing() { typed = now(); },
      // opened or closed by hand
      byHand(open) {
        stop();
        mine = false;
        closed = !open && field;
        if (open) physical = false;
      },
      // a key of a physical keyboard
      key() {
        physical = true;
        stop();
        if (mine) { mine = false; o.hide(); }
      },
    };
  }

  const api = { create, ASK_MS, HIDE_MS, STAY_MS };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2AutoKbd = api;
})(typeof window !== 'undefined' ? window : this);
