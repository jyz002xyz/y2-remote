// Touch gesture recognition (2026-12-15). Turns finger movement into mouse actions (click, drag, right click, middle
// click, scroll) and into client-side zoom and pan of the video. Sending to the host and applying the zoom are done by
// the caller (app.js).
//
// | Gesture                  | Result                                                                  |
// |--------------------------|-------------------------------------------------------------------------|
// | One-finger tap           | Left click (press and release are sent when the finger lifts)           |
// | One-finger double tap    | The second tap sends a press at the first tap's position on touch (double click) |
// | One-finger drag          | When the finger moves beyond TAP_SLOP, a press at the touch point, then motion |
// | Long press (LONG_PRESS_MS) | Right click                                                           |
// | Two-finger tap           | Right click (when the last finger lifts)                                |
// | Two-finger drag          | Scroll (movement of the fingers' center)                                |
// | Three-finger tap         | Middle click                                                            |
// | Pinch                    | Zoom in/out (during a pinch, moving the fingers' center pans as well)   |
// | Three-finger drag        | Pan (meaningful only while zoomed)                                      |
//
// The long press and the three-finger tap can be set to something else (GESTURE_CHOICES).
//
// Telling a two-finger scroll from a pinch: the "distance between the fingers" and the "fingers' center" when the second
// finger touches are the reference; whichever threshold is crossed first decides, and it does not change until all
// fingers lift (no switching midway).
// - The distance ratio changing by more than PINCH_RATIO is a pinch; the center moving more than SCROLL_SLOP is a scroll
// - In a scroll the two fingers move almost in parallel, so the distance hardly changes; in a pinch the center hardly moves
// - Since the decision does not change, fingers spreading during a scroll do not zoom, and fingers drifting during a
//   pinch do not scroll
//
// Rules so that no input stays pressed:
// - If a second finger touches during a drag (left button held), release the button and do nothing until all fingers
//   lift ('done')
// - If the number of fingers changes during a scroll, pinch or pan, do nothing until all fingers lift
// - On an isPrimary down (no other finger touching the screen), any tracked finger still left is considered missed:
//   report 'reset' (the caller sends release_all) and start over
// - On pointercancel, release the pressed button and send no click
//
// Output (passed to emit):
//   {t:'button', b, x, y}        button state (bits: 1 left, 2 right, 4 middle). x, y are the screen position (CSS px)
//   {t:'move', x, y}             movement with the button held
//   {t:'scroll', dx, dy, x, y}   movement of the two fingers' center (CSS px, since the last one). x, y is the center
//   {t:'viewStart'}              start of zoom/pan
//   {t:'view', ratio, cx0, cy0, dx, dy}  distance ratio since the start (1 for a pan), center at the start, center movement
//   {t:'reset', reason}          the state was reset (a missed finger and the like)
//
// Loaded with <script> it defines window.Y2Touch; required from Node it sets module.exports (unit tests).
(function (root) {
  'use strict';

  const TAP_SLOP = 10;          // CSS px: movement within this is a tap (not a drag)
  const LONG_PRESS_MS = 500;    // long press (right click)
  const DOUBLE_TAP_MS = 300;    // from lifting the finger of the previous tap to the next touch (double tap)
  const DOUBLE_TAP_SLOP = 30;   // CSS px: offset from the previous tap's position (double tap)
  const MULTI_TAP_MS = 400;     // time from the first touch to the last lift for a two- or three-finger tap
  const PINCH_RATIO = 0.12;     // the distance between the fingers changing by more than this ratio is a pinch
  const SCROLL_SLOP = 12;       // CSS px: the fingers' center moving more than this is a scroll (a pan with three fingers)

  const LEFT = 1, RIGHT = 2, MIDDLE = 4;

  // ---- Gesture settings ("Gestures" in the HUD, 2026-12-26) ----
  // What can be chosen: for each setting the default, then the other values. Kept by the gateway per passkey and host OS
  // (gateway/internal/prefs has the same table; its TestChoicesMatchTheClient reads this one, so it is written as JSON).
  // One- and two-finger gestures are fixed (except the long press), so that clicking and scrolling always work.
  // GESTURE_CHOICES begin
  const GESTURE_CHOICES = {
    "long_press": ["right", "middle", "none"],
    "tap3": ["middle", "right", "prev_desktop", "next_desktop", "overview", "keyboard", "hud", "zoom_reset", "none"],
    "swipe_left": ["prev_desktop", "next_desktop", "overview", "right", "middle", "keyboard", "hud", "zoom_reset", "none"],
    "swipe_right": ["next_desktop", "prev_desktop", "overview", "right", "middle", "keyboard", "hud", "zoom_reset", "none"],
    "swipe_up": ["overview", "prev_desktop", "next_desktop", "right", "middle", "keyboard", "hud", "zoom_reset", "none"],
    "swipe_down": ["none", "overview", "prev_desktop", "next_desktop", "right", "middle", "keyboard", "hud", "zoom_reset"],
    "scroll_direction": ["host", "reversed"],
    "pointer_narrow": ["1", "0.5", "0.75", "1.5", "2", "3"],
    "pointer_wide": ["1", "0.5", "0.75", "1.5", "2", "3"],
    "scroll_narrow": ["1", "0.5", "0.75", "1.5", "2", "3"],
    "scroll_wide": ["1", "0.5", "0.75", "1.5", "2", "3"]
  };
  // GESTURE_CHOICES end

  // The settings in p that differ from the defaults, without unknown ones and values that are not in the table
  function cleanPrefs(p) {
    const out = {};
    if (!p || typeof p !== 'object') return out;
    for (const [k, values] of Object.entries(GESTURE_CHOICES)) {
      const v = Object.hasOwn(p, k) ? p[k] : undefined;
      if (values.indexOf(v) > 0) out[k] = v;
    }
    return out;
  }
  // The value of setting k with the settings p (cleanPrefs)
  function prefValue(p, k) { return p && Object.hasOwn(p, k) ? p[k] : GESTURE_CHOICES[k][0]; }

  // opts: { emit(action), now() → ms, setTimer(fn, ms) → id, clearTimer(id), pref(name) → value? }
  // An action that is not a click is emitted as {t:'gesture', action, x, y}
  function createRecognizer(opts) {
    const emit = opts.emit;
    const pref = opts.pref || ((k) => GESTURE_CHOICES[k][0]);
    const now = opts.now || (() => Date.now());
    const setTimer = opts.setTimer || ((fn, ms) => setTimeout(fn, ms));
    const clearTimer = opts.clearTimer || ((id) => clearTimeout(id));
    // rest: the timer of a long press (app.js: one that waits while the page is busy, softkeys.js pressTimer)
    const rest = opts.rest || ((set, fn, ms) => set(setTimer(fn, ms)));

    const touches = new Map(); // pointerId → {x, y, x0, y0}
    let mode = 'idle';         // idle | pending | drag | dtap | long | multi | scroll | view | done
    let held = 0;              // presses sent (button bits)
    let t0 = 0;                // time the first finger touched
    let maxTouches = 0;
    let longTimer = null;
    let lastTap = null;        // {t, x, y}: the previous tap (for double-tap detection)
    let base = null;           // with two or more fingers: {cx, cy, d} (reference center and distance)
    let lastC = null;          // scroll: the previous center
    let first = null;          // one finger: {id, x, y} (the touch point)

    function centroid() {
      let x = 0, y = 0;
      for (const p of touches.values()) { x += p.x; y += p.y; }
      return { x: x / touches.size, y: y / touches.size };
    }

    function spread() {
      const ps = [...touches.values()];
      if (ps.length < 2) return 0;
      return Math.hypot(ps[0].x - ps[1].x, ps[0].y - ps[1].y);
    }

    function setButtons(b, x, y) {
      if (b === held) return;
      held = b;
      emit({ t: 'button', b, x, y });
    }

    function click(bit, x, y) {
      setButtons(bit, x, y);
      setButtons(0, x, y);
    }

    function threeFingerTap(x, y) {
      const a = pref('tap3');
      if (a === 'middle') click(MIDDLE, x, y);
      else if (a === 'right') click(RIGHT, x, y);
      else if (a !== 'none') emit({ t: 'gesture', action: a, x, y });
    }

    function stopLong() {
      if (longTimer !== null) { clearTimer(longTimer); longTimer = null; }
    }

    // Release the pressed button and do nothing until all fingers lift
    function abandon(x, y) {
      stopLong();
      if (held) setButtons(0, x, y);
      mode = 'done';
      lastTap = null;
    }

    function resetAll(reason) {
      stopLong();
      touches.clear();
      mode = 'idle';
      held = 0; // the caller releases with release_all
      lastTap = null;
      base = null;
      lastC = null;
      first = null;
      if (reason) emit({ t: 'reset', reason });
    }

    function setBase() {
      const c = centroid();
      base = { cx: c.x, cy: c.y, d: spread() };
    }

    function longPress(choice) {
      mode = 'long';
      click(choice === 'middle' ? MIDDLE : RIGHT, first.x, first.y);
    }

    // at (here and in up): the time of the event itself. A busy page handles events late, and then several right after
    // each other: a long press looked like a tap, and two slow taps like a double tap
    function down(id, x, y, isPrimary, at = now()) {
      if (touches.size > 0 && isPrimary) resetAll('stale pointer'); // a missed finger is still tracked
      if (touches.has(id)) return;
      touches.set(id, { x, y, x0: x, y0: y });
      const n = touches.size;
      maxTouches = Math.max(maxTouches, n);
      if (n === 1) {
        t0 = at;
        maxTouches = 1;
        first = { id, x, y };
        if (lastTap && at - lastTap.t <= DOUBLE_TAP_MS && Math.hypot(x - lastTap.x, y - lastTap.y) <= DOUBLE_TAP_SLOP) {
          // Second tap of a double tap: send a press at the first tap's position on touch (moving makes it a drag
          // after a double click)
          mode = 'dtap';
          first = { id, x: lastTap.x, y: lastTap.y };
          setButtons(LEFT, lastTap.x, lastTap.y);
          return;
        }
        lastTap = null;
        mode = 'pending';
        const long = pref('long_press');
        if (long === 'none') return; // a long press is then the same as a short one
        rest((timer) => { longTimer = timer; }, () => {
          longTimer = null;
          if (mode === 'pending') longPress(long);
        }, LONG_PRESS_MS);
        return;
      }
      // Second and later fingers
      switch (mode) {
        case 'pending':
          stopLong();
          mode = 'multi';
          setBase();
          break;
        case 'multi':
          setBase(); // third finger: take the reference again (pinch or scroll is not decided yet)
          break;
        case 'drag':
        case 'dtap': {
          const p = touches.get(first.id) || { x, y };
          abandon(p.x, p.y);
          break;
        }
        default:
          abandon(x, y); // long, scroll, view, done: the number of fingers changed, do nothing until they lift
      }
    }

    function move(id, x, y) {
      const p = touches.get(id);
      if (!p) return;
      p.x = x;
      p.y = y;
      switch (mode) {
        case 'pending':
          if (Math.hypot(x - p.x0, y - p.y0) > TAP_SLOP) {
            stopLong();
            mode = 'drag';
            lastTap = null;
            setButtons(LEFT, p.x0, p.y0); // press at the touch point, then move
            emit({ t: 'move', x, y });
          }
          break;
        case 'drag':
        case 'dtap':
          emit({ t: 'move', x, y });
          break;
        case 'multi': {
          const c = centroid();
          const moved = Math.hypot(c.x - base.cx, c.y - base.cy);
          if (touches.size === 2 && base.d > 0 && Math.abs(spread() / base.d - 1) > PINCH_RATIO) {
            mode = 'view';
            emit({ t: 'viewStart' });
            emitView();
          } else if (moved > SCROLL_SLOP) {
            if (touches.size === 2) {
              mode = 'scroll';
              lastC = { x: base.cx, y: base.cy };
              emitScroll();
            } else {
              mode = 'view'; // three-finger drag: pan
              base.d = 0;
              emit({ t: 'viewStart' });
              emitView();
            }
          }
          break;
        }
        case 'scroll':
          emitScroll();
          break;
        case 'view':
          emitView();
          break;
        default:
      }
    }

    function emitScroll() {
      const c = centroid();
      const dx = c.x - lastC.x, dy = c.y - lastC.y;
      lastC = c;
      if (dx !== 0 || dy !== 0) emit({ t: 'scroll', dx, dy, x: c.x, y: c.y });
    }

    function emitView() {
      const c = centroid();
      const ratio = base.d > 0 && touches.size === 2 ? spread() / base.d : 1;
      emit({ t: 'view', ratio, cx0: base.cx, cy0: base.cy, dx: c.x - base.cx, dy: c.y - base.cy });
    }

    function up(id, x, y, cancelled, tm = now()) {
      const p = touches.get(id);
      if (!p) return;
      if (!cancelled) { p.x = x; p.y = y; }
      const multiC = touches.size >= 2 && base ? { x: base.cx, y: base.cy } : null;
      touches.delete(id);
      if (cancelled) {
        // Cancelled: release the pressed button and send no click
        abandon(p.x, p.y);
      } else {
        switch (mode) {
          case 'pending':
            stopLong();
            if (tm - t0 >= LONG_PRESS_MS && pref('long_press') !== 'none') { // the timer had no chance to run
              longPress(pref('long_press'));
              break;
            }
            click(LEFT, p.x0, p.y0);
            lastTap = { t: tm, x: p.x0, y: p.y0 };
            mode = 'idle';
            break;
          case 'dtap':
            setButtons(0, first.x, first.y);
            // Keep detecting so that a third tap also lands on the same position (triple click)
            lastTap = Math.hypot(p.x - first.x, p.y - first.y) <= DOUBLE_TAP_SLOP ? { t: tm, x: first.x, y: first.y } : null;
            mode = 'idle';
            break;
          case 'drag':
            setButtons(0, p.x, p.y);
            mode = 'idle';
            break;
          case 'multi':
            // When the last finger lifts, a short touch is a two- or three-finger tap
            if (touches.size === 0) {
              if (tm - t0 <= MULTI_TAP_MS && multiC) {
                if (maxTouches === 2) click(RIGHT, multiC.x, multiC.y);
                else if (maxTouches === 3) threeFingerTap(multiC.x, multiC.y);
              }
            } else if (multiC) {
              // Fingers lifting one by one: taking a new reference from the remaining fingers would misjudge, so only
              // wait to see whether it is a tap
              base = { cx: multiC.x, cy: multiC.y, d: base.d };
              mode = 'multiUp';
            }
            break;
          case 'multiUp':
            if (touches.size === 0 && tm - t0 <= MULTI_TAP_MS && base) {
              if (maxTouches === 2) click(RIGHT, base.cx, base.cy);
              else if (maxTouches === 3) threeFingerTap(base.cx, base.cy);
            }
            break;
          case 'scroll':
          case 'view':
            if (touches.size > 0) mode = 'done'; // the number of fingers changed
            break;
          default:
        }
      }
      if (touches.size === 0) {
        stopLong();
        if (held) setButtons(0, p.x, p.y); // just in case (nothing should still be pressed here)
        mode = 'idle';
        base = null;
        lastC = null;
      }
    }

    return {
      down,
      move,
      up: (id, x, y, at) => up(id, x, y, false, at),
      cancel: (id) => up(id, 0, 0, true),
      reset: () => resetAll(null),
      get mode() { return mode; },
      get count() { return touches.size; },
      get held() { return held; },
    };
  }

  // ---- The trackpad of the notebook layout (Duo stage 2, F3 and G1, 2026-12-22) ----
  // Unlike the video (where a finger points at a place), the trackpad moves a pointer by how far the fingers slide.
  //
  // | Fingers | Gesture                              | Result                                                   |
  // |---------|--------------------------------------|----------------------------------------------------------|
  // | 1       | Tap / slide                          | Left click / move the pointer                            |
  // | 1       | Tap, then touch again and slide      | Move with the left button held (released on the lift)    |
  // | 1 + 1   | While one moves the pointer, another | Left click; the first one goes on moving                 |
  // |         | one taps                             |                                                          |
  // | 2       | Tap / slide                          | Right click / scroll                                     |
  // | 3       | Slide / tap                          | Move with the left button held / middle click            |
  // | 4       | Swipe left, right or up              | The OS's shortcut (the caller sends it)                  |
  //
  // As with the video, the number of fingers decides the gesture until every finger lifts; a change midway releases
  // the button and ignores the rest. Output: { t: 'move', dx, dy } (CSS px of finger movement), { t: 'button', b }
  // (bits as above, at the pointer), { t: 'scroll', dx, dy }, { t: 'swipe', dir } (left, right, up, down).
  const SWIPE_DIST = 40; // CSS px: four fingers moving this far is a swipe
  // The three-finger tap follows the setting (as above, a 'gesture' has no position here); what a swipe does is up to the
  // caller, which has the settings.
  // opts.aside(id) says whether a tap of this finger, beside one that moves the pointer, is a click: on the keys. On the
  // trackpad itself it may be the palm.
  function createTrackpad(opts) {
    const emit = opts.emit;
    const besides = opts.aside || (() => false);
    const pref = opts.pref || ((k) => GESTURE_CHOICES[k][0]);
    const now = opts.now || (() => Date.now());
    const touches = new Map(); // id -> { x, y }
    let mode = 'idle'; // idle | one | aside | tapdrag | multi | scroll | drag3 | swipe | done
    let held = 0;
    let t0 = 0, maxTouches = 0, moved = false;
    let lastTap = null; // { t, x, y }
    let last = null; // the previous centre
    let start = null; // the centre when the finger count was set
    let aside = null; // mode 'aside': the finger that came beside one that moves the pointer, { id, t, x, y, far }
    let quiet = false; // see down

    function centre() {
      let x = 0, y = 0;
      for (const p of touches.values()) { x += p.x; y += p.y; }
      return { x: x / touches.size, y: y / touches.size };
    }
    function setButtons(b) { if (b !== held) { held = b; emit({ t: 'button', b }); } }
    function click(bit) { setButtons(bit); setButtons(0); }
    function giveUp() { if (held) setButtons(0); mode = 'done'; }

    // how: the finger moved already (it slid off a key of the own keyboard, softkeys.js createKeyPad): 'slid', so that
    // lifting it now is no click, or 'drag' to hold the left button. 'quiet': it may have come here by mistake, and no tap
    // is a click, with any number of fingers, until every finger lifts
    function down(id, x, y, how) {
      quiet = how === 'quiet' || (quiet && touches.size > 0);
      if (touches.size === 0 && (how === 'slid' || how === 'drag')) {
        touches.set(id, { x, y });
        t0 = now(); maxTouches = 1; moved = true; lastTap = null;
        last = start = { x, y };
        mode = how === 'drag' ? 'tapdrag' : 'one';
        if (how === 'drag') setButtons(LEFT);
        return;
      }
      if (touches.size === 0) {
        t0 = now(); maxTouches = 0; moved = false;
        const again = !quiet && lastTap && t0 - lastTap.t <= DOUBLE_TAP_MS && Math.hypot(x - lastTap.x, y - lastTap.y) <= DOUBLE_TAP_SLOP * 2;
        mode = again ? 'tapdrag' : 'one';
      } else if (mode === 'drag3' || mode === 'scroll' || mode === 'swipe' || mode === 'tapdrag' && held) {
        touches.set(id, { x, y });
        giveUp();
        return;
      } else if (mode === 'one' && moved && besides(id)) {
        mode = 'aside';
        aside = { id, t: now(), x, y, far: 0 };
      } else if (mode !== 'done') {
        mode = 'multi';
      }
      touches.set(id, { x, y });
      maxTouches = Math.max(maxTouches, touches.size);
      last = centre();
      start = last;
    }

    function move(id, x, y) {
      const p = touches.get(id);
      if (!p) return;
      p.x = x; p.y = y;
      if (mode === 'done' || mode === 'idle') return;
      const c = centre();
      const dx = c.x - last.x, dy = c.y - last.y;
      const far = Math.hypot(c.x - start.x, c.y - start.y);
      if (mode === 'one' || mode === 'tapdrag') {
        if (!moved && far <= TAP_SLOP) return;
        if (!moved && mode === 'tapdrag') setButtons(LEFT);
        moved = true;
        last = c;
        emit({ t: 'move', dx, dy });
        return;
      }
      // The pointer stays where it is until it is clear what the second finger does, so that a click goes where it was
      if (mode === 'aside') {
        if (id === aside.id) aside.far = Math.max(aside.far, Math.hypot(x - aside.x, y - aside.y));
        if (aside.far <= TAP_SLOP || far <= SCROLL_SLOP) return;
        mode = 'scroll';
      }
      if (mode === 'multi') {
        if (far <= SCROLL_SLOP) return;
        moved = true;
        if (touches.size === 2) mode = 'scroll';
        else if (touches.size === 3) { mode = 'drag3'; setButtons(LEFT); }
        else if (touches.size >= 4) {
          mode = 'swipe';
        }
      }
      if (mode === 'scroll') { last = c; emit({ t: 'scroll', dx, dy }); return; }
      if (mode === 'drag3') { last = c; emit({ t: 'move', dx, dy }); return; }
      if (mode === 'swipe') {
        const ax = c.x - start.x, ay = c.y - start.y;
        if (Math.hypot(ax, ay) < SWIPE_DIST) return;
        const dir = Math.abs(ax) >= Math.abs(ay) ? (ax < 0 ? 'left' : 'right') : (ay < 0 ? 'up' : 'down');
        emit({ t: 'swipe', dir });
        mode = 'done';
      }
    }

    function up(id, cancelled) {
      if (!touches.has(id)) return;
      touches.delete(id);
      if (cancelled) { giveUp(); }
      if (touches.size > 0) {
        if (mode === 'aside') {
          if (id !== aside.id) { giveUp(); return; } // the finger that moved the pointer went first
          if (aside.far <= TAP_SLOP && now() - aside.t <= MULTI_TAP_MS) click(LEFT);
          mode = 'one';
          last = start = centre();
          return;
        }
        if (mode === 'drag3' || mode === 'scroll' || mode === 'swipe') giveUp();
        return;
      }
      const quick = now() - t0 <= MULTI_TAP_MS;
      const c = last || { x: 0, y: 0 };
      if (quiet) {
        lastTap = null;
      } else if (mode === 'one' && !moved) {
        click(LEFT);
        lastTap = { t: now(), x: c.x, y: c.y };
      } else if (mode === 'tapdrag' && !moved) {
        click(LEFT); // the second tap of a double click
        lastTap = null;
      } else if (mode === 'multi' && !moved && quick) {
        if (maxTouches === 2) click(RIGHT);
        else if (maxTouches === 3) {
          const a = pref('tap3');
          if (a === 'middle') click(MIDDLE);
          else if (a === 'right') click(RIGHT);
          else if (a !== 'none') emit({ t: 'gesture', action: a });
        }
        lastTap = null;
      } else {
        lastTap = null;
      }
      if (held) setButtons(0);
      mode = 'idle';
    }

    return {
      down, move,
      up: (id) => up(id, false),
      cancel: (id) => up(id, true),
      reset: () => { touches.clear(); if (held) setButtons(0); mode = 'idle'; lastTap = null; },
      size: () => touches.size,
      get mode() { return mode; },
      get held() { return held; },
    };
  }

  // createAfterSlide says whether a touch on a key of the own keyboard is meant for the trackpad (2026-12-28). A finger
  // that slid on the keys moved the pointer, and what often follows is a click: for opts.keep() ms a touch goes to the
  // trackpad. After a click only a touch at the same place does, for a double click. After anything else (scrolling,
  // dragging) the keys are keys again at once, and so they are after a way shorter than SLIDE_CLICK_PX: that may have been
  // a finger that slipped while typing, and the next key must not click.
  // keep() is one of AFTER_SLIDE_MS (2026-12-31: 700 ms was too short for many). With Infinity the touches go to the
  // trackpad until end(), whatever they do there.
  // The second touch of a double click has to be within AGAIN_MS and AGAIN_PX: whoever types right after a click mostly
  // hits another key, and that one must not click.
  const AFTER_SLIDE_MS = { short: 1200, normal: 2500, long: 5000, stay: Infinity }, SLIDE_CLICK_PX = 40;
  const AGAIN_MS = 350, AGAIN_PX = 24;
  function createAfterSlide(opts) {
    const now = (opts && opts.now) || (() => Date.now());
    const clock = (opts && opts.clock) || now; // the time it is for the page (now: that of the touch it handles)
    const keep = (opts && opts.keep) || (() => AFTER_SLIDE_MS.normal);
    let until = -Infinity, at = null;
    let second = false; // the touch that is down now is the second one of a double click, however late it is lifted
    return {
      // lifted: the last finger lifted. what: 'slide' (one finger moved the pointer; far: how far it got from where it
      // touched), 'click' (at x, y) or anything else
      lifted(what, x, y, far) {
        if (until === Infinity) return;
        if (what === 'click' && second) what = ''; // what follows is typing
        second = false;
        until = what === 'slide' && far >= SLIDE_CLICK_PX ? now() + keep() : what === 'click' ? now() + AGAIN_MS : -Infinity;
        at = what === 'click' ? { x, y } : null;
      },
      // takes: a finger touches at x, y. Does it go to the trackpad?
      takes(x, y) {
        const yes = now() <= until && (!at || Math.hypot(x - at.x, y - at.y) <= AGAIN_PX);
        second = yes && at !== null;
        return yes;
      },
      again: () => at !== null && now() <= until, // only the second touch of a double click is taken now
      left: () => Math.max(0, until - clock()), // (for a timer and for what is drawn)
      end() { until = -Infinity; at = null; second = false; },
    };
  }

  const api = { createRecognizer, createTrackpad, createAfterSlide, AFTER_SLIDE_MS, SLIDE_CLICK_PX, AGAIN_MS, AGAIN_PX, TAP_SLOP, LONG_PRESS_MS, DOUBLE_TAP_MS, DOUBLE_TAP_SLOP, MULTI_TAP_MS,
    PINCH_RATIO, SCROLL_SLOP, SWIPE_DIST, GESTURE_CHOICES, cleanPrefs, prefValue };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Touch = api;
})(typeof window !== 'undefined' ? window : this);
