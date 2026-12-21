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

  const api = { KEYBOARD_MIN_PX, keyboardOpen, keyboardLayout };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Layout = api;
})(typeof window !== 'undefined' ? window : this);
