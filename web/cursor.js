// Draws the host cursor locally (stage 3; docs/ARCHITECTURE.md).
// Receives cursor_shape on control (the shape, once per id) and the state on the cursor channel ({id, x, y, host}) from
// the gateway and draws it over the video. Does nothing while the helper draws it into the video (embedded).
//
//   - Mouse: the host's shape is redrawn at the size shown on the video and becomes the CSS cursor (drawn at the local
//     pointer position, so there is no lag). Rebuilt when the zoom, the window size or the shape changes. Shapes larger
//     than MAX_CSS are drawn with an element on top
//   - When the cursor moved on the host side (host): an element is drawn on top at that position, and the CSS cursor is
//     hidden until the local mouse moves next
//   - Touch (devices without a visible pointer): an element is drawn on top, at the position of the last local action;
//     at the host position only when it moved on the host side
//   - id 0 (outside the video, hidden, empty shape): not drawn (cursor: none for the mouse)
//   - When the shape a state refers to has not arrived yet (possible, since they use different channels), nothing is
//     drawn until it arrives
'use strict';

window.Y2Cursor = (() => {
  const MAX_CSS = 128;     // largest size used as the CSS cursor (CSS px; browsers may ignore or shrink large cursors)
  const MAX_SHAPES = 256;  // number of shapes kept (the gateway remembers up to 128 without resending)

  function create({ video, overlay, log }) {
    const shapes = new Map(); // id -> { m, url, img, ready }
    let mode = null;          // the helper's drawing mode (client / embedded), learned from cursor_mode
    let st = null;            // last state
    let kind = matchMedia('(hover: hover) and (pointer: fine)').matches ? 'mouse' : 'touch';
    let hostView = false;     // mouse: drawn on top at the host-side position (until the local mouse moves)
    let mouse = null;         // local mouse position (normalized coordinates; for drawing large shapes on top)
    let local = null;         // local touch position (normalized coordinates)
    let appliedCursor = null; // the value put in video.style.cursor
    let desc = '';            // summary of how it is drawn (for the self-test log; logged only when it changes)
    let lastReady = null;     // shape drawn last (kept being drawn until the new shape's image is decoded)
    const cssCache = new Map(); // "id|width|height|dpr" -> CSS cursor value

    // Displayed video area without the object-fit: contain letterbox (including zoom)
    function area() {
      const r = video.getBoundingClientRect();
      const vw = video.videoWidth || r.width, vh = video.videoHeight || r.height;
      if (!vw || !vh || !r.width || !r.height) return null;
      const k = Math.min(r.width / vw, r.height / vh);
      const cw = vw * k, ch = vh * k;
      return { ox: r.left + (r.width - cw) / 2, oy: r.top + (r.height - ch) / 2, cw, ch };
    }

    // Displayed size of the shape (CSS px) and its hotspot
    function geom(e, a) {
      const w = e.m.dw * a.cw, h = e.m.dh * a.ch;
      return { w, h, hx: e.m.hx * w / e.m.w, hy: e.m.hy * h / e.m.h };
    }

    function setCursor(v) {
      if (v === appliedCursor) return;
      appliedCursor = v;
      video.style.cursor = v;
    }

    // Redraw the shape at the displayed size and build the CSS cursor value (matched to the screen's pixel density,
    // passed with image-set)
    function cssFor(e, g) {
      const dpr = window.devicePixelRatio || 1;
      const pw = Math.max(1, Math.round(g.w * dpr)), ph = Math.max(1, Math.round(g.h * dpr));
      const key = `${e.m.id}|${pw}|${ph}|${dpr}`;
      let v = cssCache.get(key);
      if (v !== undefined) return v;
      const c = document.createElement('canvas');
      c.width = pw;
      c.height = ph;
      const x = c.getContext('2d');
      x.imageSmoothingEnabled = true;
      x.imageSmoothingQuality = 'high';
      x.drawImage(e.img, 0, 0, pw, ph);
      const url = c.toDataURL('image/png');
      const hx = Math.min(Math.max(0, Math.round(g.hx)), Math.max(0, Math.ceil(g.w) - 1));
      const hy = Math.min(Math.max(0, Math.round(g.hy)), Math.max(0, Math.ceil(g.h) - 1));
      // Try the accepted syntaxes in order (both Chrome and Safari have a version of image-set usable for cursor)
      v = null;
      for (const cand of [`image-set(url("${url}") ${dpr}x) ${hx} ${hy}, auto`,
        `-webkit-image-set(url("${url}") ${dpr}x) ${hx} ${hy}, auto`]) {
        if (CSS.supports('cursor', cand)) { v = cand; break; }
      }
      if (v === null && dpr === 1) v = `url("${url}") ${hx} ${hy}, auto`;
      if (cssCache.size > 64) cssCache.clear();
      cssCache.set(key, v);
      return v;
    }

    function showOverlay(e, g, a, x, y) {
      // Do not draw outside the video area (#stage) (when zoomed, the hotspot can land in the HUD's space)
      const r = video.parentElement.getBoundingClientRect();
      const px = a.ox + x * a.cw, py = a.oy + y * a.ch;
      if (px < r.left || px > r.right || py < r.top || py > r.bottom) {
        overlay.hidden = true;
        return;
      }
      if (overlay.getAttribute('src') !== e.url) overlay.src = e.url;
      overlay.style.width = g.w + 'px';
      overlay.style.height = g.h + 'px';
      overlay.style.transform = `translate(${a.ox + x * a.cw - g.hx}px, ${a.oy + y * a.ch - g.hy}px)`;
      overlay.hidden = false;
    }

    function note(d) {
      if (d === desc) return;
      desc = d;
      if (log) log(`cursor render ${d}`);
    }

    function render() {
      if (mode !== 'client') {
        overlay.hidden = true;
        setCursor('');
        note(`off mode=${mode || 'none'}`);
        return;
      }
      let e = st && st.id ? shapes.get(st.id) : null;
      // Right after the shape changed, before the new shape's image is decoded: keep drawing the previous shape (avoids
      // a momentary disappearance)
      if (e && !e.ready && lastReady) e = lastReady;
      if (!st || st.id === 0 || !e || !e.ready) {
        overlay.hidden = true;
        setCursor(kind === 'mouse' && st && (st.id === 0 || (e && !e.ready) || !e) ? 'none' : '');
        note(`hidden kind=${kind} reason=${!st ? 'nostate' : st.id === 0 ? 'id0' : 'noshape'}`);
        return;
      }
      const a = area();
      if (!a) { overlay.hidden = true; return; }
      lastReady = e;
      const g = geom(e, a);
      if (kind === 'touch') {
        setCursor('');
        const p = st.host || !local ? st : local;
        showOverlay(e, g, a, p.x, p.y);
        note(`overlay kind=touch pos=${p === st ? 'host' : 'local'}`);
        return;
      }
      if (hostView) {
        setCursor('none');
        showOverlay(e, g, a, st.x, st.y);
        note('overlay kind=mouse pos=host');
        return;
      }
      const css = g.w <= MAX_CSS && g.h <= MAX_CSS ? cssFor(e, g) : null;
      if (css) {
        overlay.hidden = true;
        setCursor(css);
        note(`css kind=mouse size=${Math.round(g.w)}x${Math.round(g.h)}`);
        return;
      }
      // Large shape: drawn on top at the local mouse position (the element on top has pointer-events: none)
      setCursor('none');
      const p = mouse || st;
      showOverlay(e, g, a, p.x, p.y);
      note('overlay kind=mouse pos=local reason=large');
    }

    return {
      // The helper's drawing mode (cursor_mode)
      setMode(m) {
        mode = m;
        if (m !== 'client') hostView = false;
        render();
      },
      shape(m) {
        if (shapes.has(m.id)) return;
        if (shapes.size >= MAX_SHAPES) shapes.delete(shapes.keys().next().value);
        const e = { m, url: 'data:image/png;base64,' + m.png, img: new Image(), ready: false };
        shapes.set(m.id, e);
        e.img.src = e.url;
        e.img.decode().then(() => {
          e.ready = true;
          if (st && st.id === m.id) render();
        }).catch(() => { if (log) log(`cursor shape decode failed id=${m.id}`); });
      },
      state(s) {
        st = s;
        if (s.host && kind === 'mouse' && s.id !== 0) hostView = true;
        render();
      },
      // A local pointer action (x, y are normalized coordinates; type is PointerEvent.pointerType or 'touch')
      local(x, y, type) {
        const k = type === 'mouse' ? 'mouse' : 'touch';
        const changed = k !== kind;
        kind = k;
        if (k === 'mouse') {
          mouse = { x, y };
          // While drawn as the CSS cursor, there is no need to redraw on every move
          if (!changed && !hostView && overlay.hidden) return;
          hostView = false;
        } else {
          local = { x, y };
        }
        render();
      },
      // The zoom, the window or the video size changed
      relayout() { render(); },
      // Helper disconnected or connection re-established: forget the shapes and the state (the gateway sends them again)
      reset() {
        shapes.clear();
        cssCache.clear();
        lastReady = null;
        st = null;
        mode = null;
        hostView = false;
        render();
      },
      get mode() { return mode; },
      get desc() { return desc; },
    };
  }

  return { create, MAX_CSS };
})();
