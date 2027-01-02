// Layout while a software keyboard is open (F1, 2026-12-21). On iOS the keyboard covers the bottom of the page without
// changing window.innerHeight; only window.visualViewport shrinks. While it is open, the video, the HUD bar and the key
// row are put inside the visible area: the key row right above the keyboard, the HUD bar above the key row, and the
// video in the rest (object-fit: contain keeps its aspect ratio).
//
// Pure functions (unit tests in web/test/layout.test.js); app.js applies the result.
// Loaded with <script> it defines window.Y2Layout; required from Node it sets module.exports.
(function (root) {
  'use strict';

  // A keyboard is taken to be open when input is active (the input field has the focus) and the visible area is at
  // least this much shorter than the window. Smaller differences are the browser's own bars
  const KEYBOARD_MIN_PX = 120;

  // keyboardOpen: active is whether the input field has the focus; innerHeight is window.innerHeight; vv is
  // window.visualViewport (null where there is none). A pinch zoom of the page also makes vv shorter (by its scale),
  // so the height is compared at scale 1
  function keyboardOpen(active, innerHeight, vv) {
    if (!active || !vv || !(innerHeight > 0) || !(vv.height > 0)) return false;
    const scale = vv.scale > 0 ? vv.scale : 1;
    return innerHeight - vv.height * scale >= KEYBOARD_MIN_PX;
  }

  // pageFitPlace places the button that undoes a zoom of the whole page: at the top of the visible area vv, in the
  // middle, at the size it has without a zoom. null: the page is not zoomed. pageWidth is the width of the page; how much
  // of it is visible tells the zoom. vv.scale does not: it may contain the text size that somebody chose in the browser,
  // which this button could not undo. hidden is whether the button is hidden now; it is shown from PAGE_ZOOMED on and
  // stays until the page is back, so that it does not flicker in between
  const PAGE_ZOOMED = 1.05, PAGE_BACK = 1.01, PAGE_FIT_W = 220, PAGE_FIT_TOP = 60;
  function pageFitPlace(vv, pageWidth, hidden) {
    if (!vv || !(vv.width > 0) || !(pageWidth / vv.width >= (hidden ? PAGE_ZOOMED : PAGE_BACK))) return null;
    const scale = vv.width / pageWidth;
    return { left: vv.offsetLeft + (vv.width - PAGE_FIT_W * scale) / 2, top: vv.offsetTop + PAGE_FIT_TOP * scale, scale };
  }

  // keyboardLayout places the parts in the visible area vv ({ offsetLeft, offsetTop, width, height }; the page's
  // fixed elements are positioned against the layout viewport, so the offsets are added). rowH is the key row's height
  // (0 when hidden), barH the HUD bar's height. Returns rectangles { left, top, width, height } in CSS pixels
  function keyboardLayout(vv, rowH, barH) {
    const left = Math.round(vv.offsetLeft || 0);
    const top = Math.round(vv.offsetTop || 0);
    const width = Math.max(0, Math.round(vv.width));
    const height = Math.max(0, Math.round(vv.height));
    rowH = Math.max(0, Math.round(rowH || 0));
    barH = Math.max(0, Math.round(barH || 0));
    // The video keeps at least a quarter of the visible area; the bar gives way first (it scrolls inside), then the row
    const minStage = Math.round(height / 4);
    barH = Math.min(barH, Math.max(0, height - rowH - minStage));
    rowH = Math.min(rowH, Math.max(0, height - minStage));
    const rowTop = top + height - rowH;
    const barTop = rowTop - barH;
    return {
      stage: { left, top, width, height: Math.max(0, barTop - top) },
      bar: { left, top: barTop, width, height: barH },
      row: { left, top: rowTop, width, height: rowH },
    };
  }

  // ---- The notebook layout (Duo stage 2, 2026-12-22): the video above, the own keyboard and trackpad below ----
  // splitOf decides whether (and where) the screen is split in two, top and bottom.
  //   segments: window.viewport.segments (DOMRects, Viewport Segments API; Safari 27.1 on iPhone Duo behind a flag),
  //   manual: the HUD switch is on, ratio: the share of the top part for the manual switch (0.5 to 0.7),
  //   width, height: the window.
  // Returns { top: {top, height}, bottom: {top, height}, source: 'segments' | 'manual' } or null (not split). Two
  // segments one above the other split the screen at the fold (nothing is put in the gap between them). Side-by-side
  // segments (a book) are not used for this (decided 2026-12-21, Q4).
  const NOTEBOOK_MIN_BOTTOM = 220; // CSS px: a bottom part lower than this cannot hold the keyboard and the trackpad
  function splitOf(segments, manual, ratio, width, height) {
    if (segments && segments.length === 2) {
      const [a, b] = [...segments].sort((p, q) => p.top - q.top);
      const stacked = a.top + a.height <= b.top + 1 && Math.abs(a.left - b.left) < 1 && Math.abs(a.width - b.width) < 1;
      if (stacked && b.height >= NOTEBOOK_MIN_BOTTOM) {
        return { top: { top: Math.round(a.top), height: Math.round(a.height) }, bottom: { top: Math.round(b.top), height: Math.round(b.height) }, source: 'segments' };
      }
    }
    if (!manual || !(height > 0)) return null;
    const r = Math.min(0.7, Math.max(0.5, ratio || 0.55));
    const topH = Math.round(height * r);
    if (height - topH < NOTEBOOK_MIN_BOTTOM) return null;
    return { top: { top: 0, height: topH }, bottom: { top: topH, height: height - topH }, source: 'manual' };
  }

  // fitStage (2026-12-22): with the manual split, the top part shrinks to the video's height at the host screen's
  // aspect (width / height), and the height left over goes to the bottom part (the keyboard and the trackpad); the
  // ratio of the manual switch is then an upper limit. A split at the fold (segments) is kept as it is: the bottom part
  // cannot cross the fold. Returns the split to use.
  const STAGE_MIN = 120; // CSS px: the top part is never lower than this
  function fitStage(split, width, aspect) {
    if (!split || split.source !== 'manual' || !(aspect > 0) || !(width > 0)) return split;
    const want = Math.max(STAGE_MIN, Math.ceil(width / aspect));
    if (want >= split.top.height) return split;
    const top = { top: split.top.top, height: want };
    const bottomTop = top.top + want;
    const bottom = { top: bottomTop, height: split.bottom.top + split.bottom.height - bottomTop };
    return { top, bottom, source: split.source };
  }

  // notebookLayout places the parts: the video in the top part; in the bottom part, the HUD bar (barH), the strip of
  // word suggestions (stripH, 0 for none; E1), the keyboard (six rows) and the trackpad under it. Row heights shrink
  // with a low bottom part (KEY_ROW_MIN to KEY_ROW_MAX) so that the trackpad keeps at least PAD_MIN. width is the
  // window's width. Returns rectangles { left, top, width, height }.
  // big: the big-key layout (five rows, up to BIG_ROW_MAX each). five: five rows of the ordinary height (the touch bar has
  // the F keys then).
  const KEY_ROW_MIN = 26, KEY_ROW_MAX = 44, BIG_ROW_MAX = 54, PAD_MIN = 80, STRIP_H = 30;
  // The strip with the touch bar is higher, with a gap to the keys below it, where the bottom part has the room
  const BAR_H = 42, BAR_ROOM = 300;
  function stripHeight(bar, split, barH) { return bar && split.bottom.height - (barH || 0) >= BAR_ROOM ? BAR_H : STRIP_H; }
  // The choice between the full keyboard and the big keys is kept for each of these two widths of the window: a folding
  // phone is both narrow (its outer screen, half of its inner one) and wide, where the full keyboard's keys are big
  // enough. From WIDE_MIN on, a letter key of the full keyboard is about 38 px or wider
  const WIDE_MIN = 600;
  function widthClass(width) { return width >= WIDE_MIN ? 'wide' : 'narrow'; }
  // slim (2026-12-28): the keys are the trackpad too (softkeys.js createKeyPad, face), and under them only a low bar is
  // left to tap on. The height gained goes to the keys first ('keys') or to the video ('video'). What the keys do not
  // take goes to the video in both, except when the fold is in between. lost: what the low bar loses at its bottom (the
  // home indicator). 'none' (2027-01-02): nothing is left under the keys but what the home indicator takes (lost); the
  // height goes to the keys first. padGone: so it is. Where the fold is in between and the keys leave room for a whole
  // trackpad, that is one
  const PAD_SLIM = 56, KEY_ROW_TALL = 56, BIG_ROW_TALL = 66;
  function notebookLayout(split, width, barH, stripH, big, slim, lost, five) {
    const low = (slim === 'none' ? 0 : PAD_SLIM) + Math.max(0, Math.round(lost || 0));
    width = Math.max(0, Math.round(width));
    barH = Math.max(0, Math.round(barH || 0));
    const b = split.bottom;
    stripH = Math.max(0, Math.min(Math.round(stripH || 0), b.height - barH));
    const room = Math.max(0, b.height - barH - stripH);
    const rows = big || five ? 5 : 6;
    const rowMax = slim === 'keys' || slim === 'none' ? (big ? BIG_ROW_TALL : KEY_ROW_TALL) : (big ? BIG_ROW_MAX : KEY_ROW_MAX);
    const rowH = Math.max(KEY_ROW_MIN, Math.min(rowMax, Math.floor((room - (slim ? low : PAD_MIN)) / rows)));
    const kbH = Math.min(room, rowH * rows);
    const gain = slim && split.source === 'manual' ? Math.max(0, room - kbH - low) : 0;
    const top = b.top + gain;
    const kbTop = top + barH + stripH;
    return {
      stage: { left: 0, top: split.top.top, width, height: split.top.height + gain },
      bar: { left: 0, top, width, height: barH },
      strip: { left: 0, top: top + barH, width, height: stripH },
      keyboard: { left: 0, top: kbTop, width, height: kbH, rowH },
      pad: { left: 0, top: kbTop + kbH, width, height: Math.max(0, room - kbH - gain) },
      padGone: slim === 'none' && room - kbH - gain - low < PAD_MIN,
    };
  }

  const api = { KEYBOARD_MIN_PX, keyboardOpen, keyboardLayout, pageFitPlace, PAGE_FIT_W, NOTEBOOK_MIN_BOTTOM, splitOf, fitStage, STAGE_MIN, notebookLayout, KEY_ROW_MIN, KEY_ROW_MAX, BIG_ROW_MAX,
    PAD_MIN, PAD_SLIM, KEY_ROW_TALL, BIG_ROW_TALL, STRIP_H, BAR_H, stripHeight, WIDE_MIN, widthClass };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Layout = api;
})(typeof window !== 'undefined' ? window : this);
