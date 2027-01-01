// The own keyboard that comes and goes by itself (2026-12-28; the switch "Open by itself" in the Settings tab, off by
// default). The host says when a text field has the focus (text_field; Linux, IBus). Only the own keyboard: iOS opens
// its keyboard only during a tap, and the host's answer comes after it.
//
// It should not get in the way, so:
//   - it opens only soon after a tap or a click of this person, not when a window takes the focus by itself
//   - a tap while a field has the focus already opens it too, if the field still has it a moment later (STAY_MS)
//   - it closes only what it opened itself, and only when no field got the focus for a moment (HIDE_MS)
//   - it does neither while a finger is down or while a second tap can still come, which would land somewhere else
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

  const AGAIN_MS = 350; // the second tap of a double tap still lands on the picture as it was (touch.js DOUBLE_TAP_MS)
  const BUSY_MS = 50;

  // create({ show, hide, isOpen, busy, now, setTimer, clearTimer }): show() the own keyboard (false: no room for it) and
  // hide() it; isOpen(): this or the device's keyboard is open; busy(): a finger is down or a button is held
  function create(o) {
    const busy = o.busy || (() => false);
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
        const more = Math.max(typed + TYPED_MS, tapped + AGAIN_MS) - now();
        if (more > 0) leave(more);
        else if (busy()) leave(BUSY_MS);
        else { mine = false; o.hide(); }
      }, ms);
    }
    function open() {
      if (closed || physical || o.isOpen()) return;
      const more = tapped + AGAIN_MS - now();
      if (more > 0 || busy()) timer = setTimer(() => { timer = null; open(); }, Math.max(more, BUSY_MS));
      else mine = o.show() !== false;
    }
    function stop() { if (timer !== null) { clearTimer(timer); timer = null; } }
    function forget() { stop(); field = mine = closed = physical = false; tapped = -Infinity; }

    return {
      // the switch, and whether the host can say it
      enable(v) { if (v !== on) { on = v; forget(); } },
      // a tap or a click was sent to the host
      tap() {
        tapped = now();
        if (!field) return;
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
      // the host was asked anew (a new connection, or a new screen sharing): it says so if a field has the focus, but not
      // that none has. What it opened closes, unless the host says so now
      again() {
        closed = false;
        tapped = -Infinity;
        this.field(false);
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
        if (mine) { stop(); mine = false; o.hide(); }
      },
    };
  }

  const SETTLE_MS = 400; // less than the time in which a person sees what moved and aims again

  // createGuard({ now, drawn }) drops the taps that were aimed at what was there before the page moved by itself, at a time
  // that the host can choose: moved(where) is told what moved ('all', or 'bar' for the bar and its buttons only), and
  // drops(type, id, at, inBar) says for each pointer event whether to ignore it; at: when it happened (its timeStamp, on
  // the clock of now()). The page can be busy just then (it reads the dictionary for the keyboard), so the time counts
  // from when the change could be seen, drawn(fn), and to when the finger came down, not to when the page got to it.
  // A finger is ignored until it is lifted, and so is its click. A finger that was down before goes on. However often
  // things move, taps are dropped for MOST_MS of any 2 * MOST_MS at most, and from then on a change goes unguarded: the
  // page can always be used
  const MOST_MS = 3000, WAIT_MS = 1000;
  function createGuard(o) {
    // 'bar' is for a tap on the bar, where both kinds of changes count, 'all' for one elsewhere
    const until = { all: -Infinity, bar: -Infinity };
    const spans = { all: [], bar: [] }; // the times in which taps were dropped, [from, to], the last one maybe still open
    const last = { all: 0, bar: 0 };
    const dropped = new Set();
    // left: for how much longer taps may be dropped at the time t
    const left = (where, t) => {
      const from = t - 2 * MOST_MS;
      spans[where] = spans[where].filter((s) => s[1] > from);
      return MOST_MS - spans[where].reduce((sum, s) => sum + Math.max(0, Math.min(s[1], t) - Math.max(s[0], from)), 0);
    };
    // (the time until it is drawn counts as well, as taps are dropped then; but of one long wait, in which the page did
    // nothing at all, only WAIT_MS: a tap that came then was made blindly. What was dropped before that wait keeps its time)
    const since = { all: 0, bar: 0 }; // while something is not drawn yet: when the last thing was, or when the wait began
    const start = (where) => {
      const t = o.now();
      if (left(where, t) <= 0) return () => {};
      const list = spans[where];
      if (until[where] !== Infinity) since[where] = t;
      if (!list.length || list[list.length - 1][1] < t) list.push([t, 0]);
      const n = ++last[where];
      list[list.length - 1][1] = until[where] = Infinity;
      return () => { // drawn
        const d = o.now(), open = spans[where][spans[where].length - 1], waited = since[where];
        since[where] = d;
        if (d - waited > WAIT_MS) { // (however many changes came in that one wait)
          if (open[0] < waited) spans[where].push([open[0], waited]);
          open[0] = d - WAIT_MS;
          spans[where].sort((a, b) => a[0] - b[0]);
        }
        if (n !== last[where]) return; // a later change has not been drawn yet
        open[1] = until[where] = d + Math.max(0, Math.min(SETTLE_MS, left(where, d)));
      };
    };
    return {
      moved(where) {
        const drawn = (where === 'all' ? ['all', 'bar'] : ['bar']).map(start);
        o.drawn(() => { for (const f of drawn) f(); });
      },
      drops(type, id, at, inBar) {
        if (type === 'pointerdown') {
          dropped.delete(id); // the browser may use a number again
          if (at < until[inBar ? 'bar' : 'all']) dropped.add(id);
        }
        return dropped.has(id);
      },
    };
  }

  const api = { create, createGuard, ASK_MS, HIDE_MS, STAY_MS, AGAIN_MS, BUSY_MS, SETTLE_MS, MOST_MS };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2AutoKbd = api;
})(typeof window !== 'undefined' ? window : this);
