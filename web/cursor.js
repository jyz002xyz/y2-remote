// ホストのカーソルを手元で描く（段階 3。docs/ARCHITECTURE.md）。
// ゲートウェイから control の cursor_shape（形、id ごとに 1 回）と cursor チャネルの状態（{id, x, y, host}）を受け、
// 映像に重ねて描く。ヘルパーが映像に描き込む方式（embedded）のときは何もしない。
//
//   - マウス：ホストの形を、映像に表示している大きさに描き直して CSS の cursor にする（手元のポインタの位置に描くので、
//     遅れがない）。拡大・ウィンドウの大きさ・形が変わったら作り直す。MAX_CSS を超える大きさは、要素を重ねて描く
//   - ホスト側でカーソルが動いた（host）とき：その位置に要素を重ねて描き、手元のマウスが次に動くまで CSS の cursor は消す
//   - タッチ（ポインタが見えない端末）：要素を重ねて描く。位置は手元で操作した位置。ホスト側で動いたときだけホストの位置
//   - id 0（映像の外・隠れている・空の形）：描かない（マウスは cursor: none）
//   - 状態が参照する形がまだ届いていない（チャネルが違うので起こりうる）ときは、届くまで描かない
'use strict';

window.Y2Cursor = (() => {
  const MAX_CSS = 128;     // CSS の cursor にする大きさの上限（CSS px。ブラウザが大きいカーソルを無視・縮小することがある）
  const MAX_SHAPES = 256;  // 覚える形の数（ゲートウェイは 128 個まで送り直さずに覚えている）

  function create({ video, overlay, log }) {
    const shapes = new Map(); // id → { m, url, img, ready }
    let mode = null;          // ヘルパーの描き方（client / embedded）。cursor_mode で知る
    let st = null;            // 最後の状態
    let kind = matchMedia('(hover: hover) and (pointer: fine)').matches ? 'mouse' : 'touch';
    let hostView = false;     // マウス：ホスト側の動きの位置に重ねて描いている（手元のマウスが動くまで）
    let mouse = null;         // マウスの手元の位置（正規化座標。大きい形を重ねて描くとき用）
    let local = null;         // タッチの手元の位置（正規化座標）
    let appliedCursor = null; // video.style.cursor に入れた値
    let desc = '';            // 描き方の要約（自己テストのログ用。変わったときだけ出す）
    let lastReady = null;     // 最後に描いた形（新しい形の画像を展開し終えるまでは、これを描き続ける）
    const cssCache = new Map(); // 「id|幅|高さ|dpr」→ CSS の cursor の値

    // object-fit: contain の余白を除いた、映像の表示領域（拡大を含む）
    function area() {
      const r = video.getBoundingClientRect();
      const vw = video.videoWidth || r.width, vh = video.videoHeight || r.height;
      if (!vw || !vh || !r.width || !r.height) return null;
      const k = Math.min(r.width / vw, r.height / vh);
      const cw = vw * k, ch = vh * k;
      return { ox: r.left + (r.width - cw) / 2, oy: r.top + (r.height - ch) / 2, cw, ch };
    }

    // 形の表示の大きさ（CSS px）とホットスポット
    function geom(e, a) {
      const w = e.m.dw * a.cw, h = e.m.dh * a.ch;
      return { w, h, hx: e.m.hx * w / e.m.w, hy: e.m.hy * h / e.m.h };
    }

    function setCursor(v) {
      if (v === appliedCursor) return;
      appliedCursor = v;
      video.style.cursor = v;
    }

    // 形を表示の大きさで描き直して、CSS の cursor の値を作る（画面の画素の密度に合わせ、image-set で渡す）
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
      // 受け付けられる書き方を順に試す（image-set は Chrome・Safari とも cursor で使える版がある）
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
      // 映像の領域（#stage）の外は描かない（拡大していると、ホットスポットが HUD の余白に出ることがある）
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
      // 形が切り替わった直後で、新しい形の画像をまだ展開していない：前の形を描き続ける（一瞬消えるのを避ける）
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
      // 大きい形：手元のマウスの位置に重ねて描く（重ねる要素は pointer-events: none）
      setCursor('none');
      const p = mouse || st;
      showOverlay(e, g, a, p.x, p.y);
      note('overlay kind=mouse pos=local reason=large');
    }

    return {
      // ヘルパーの描き方（cursor_mode）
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
      // 手元のポインタの操作（x, y は正規化座標、type は PointerEvent.pointerType か 'touch'）
      local(x, y, type) {
        const k = type === 'mouse' ? 'mouse' : 'touch';
        const changed = k !== kind;
        kind = k;
        if (k === 'mouse') {
          mouse = { x, y };
          // CSS の cursor で描いている間は、動くたびに描き直す必要はない
          if (!changed && !hostView && overlay.hidden) return;
          hostView = false;
        } else {
          local = { x, y };
        }
        render();
      },
      // 拡大・ウィンドウ・映像の大きさが変わった
      relayout() { render(); },
      // ヘルパーの切断・接続の張り直し：形と状態を忘れる（ゲートウェイが送り直す）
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
