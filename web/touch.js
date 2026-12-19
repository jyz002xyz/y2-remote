// タッチ操作の判定（2026-12-15）。指の動きを、マウスの操作（クリック・ドラッグ・右クリック・中クリック・スクロール）と、
// クライアント側の映像の拡大・表示位置の移動に変換する。ホストへの送信と拡大の適用は呼び出し側（app.js）が行う。
//
// | 操作                     | 結果                                                               |
// |--------------------------|--------------------------------------------------------------------|
// | 1 本指のタップ           | 左クリック（指を離した時点で押下と解放を送る）                     |
// | 1 本指のダブルタップ     | 2 回目は、触れた時点で 1 回目の位置に押下を送る（ダブルクリック） |
// | 1 本指のドラッグ         | 指が TAP_SLOP を超えて動いた時点で、触れた位置に押下を送り、移動   |
// | 長押し（LONG_PRESS_MS）  | 右クリック                                                         |
// | 2 本指のタップ           | 右クリック（最後の指を離した時点）                                 |
// | 2 本指のドラッグ         | スクロール（指の中心の移動量）                                     |
// | 3 本指のタップ           | 中クリック                                                         |
// | ピンチ                   | 拡大・縮小（ピンチの間は、指の中心の移動で表示位置も動く）         |
// | 3 本指のドラッグ         | 表示位置の移動（拡大中だけ意味がある）                             |
//
// 2 本指のスクロールとピンチの区別：2 本目が触れた時点の「指の間の距離」と「指の中心」を基準にし、
// 先に閾値を超えたほうに決めて、指をすべて離すまで変えない（途中で切り替えない）。
// - 距離の比が PINCH_RATIO を超えて変わればピンチ、中心が SCROLL_SLOP を超えて動けばスクロール
// - スクロールでは 2 本の指がほぼ平行に動くので距離はほとんど変わらず、ピンチでは中心はあまり動かない
// - 決めた後に切り替えないので、スクロールの途中で指の間が広がっても拡大されず、ピンチの途中で指が流れてもスクロールしない
//
// 押されたままの入力を残さないための決まり：
// - ドラッグ中（左ボタンを押している）に 2 本目が触れたら、ボタンを離して、指をすべて離すまで何もしない（'done'）
// - スクロール・ピンチ・表示位置の移動の途中で指の数が変わったら、指をすべて離すまで何もしない
// - isPrimary の down（画面に触れている指がほかにない）で、追跡中の指が残っていれば、取りこぼしとみなして
//   'reset' を知らせ（呼び出し側が release_all を送る）、初めからやり直す
// - pointercancel では、押しているボタンを離し、クリックは送らない
//
// 出力（emit に渡す）：
//   {t:'button', b, x, y}        ボタンの状態（ビット：1 左・2 右・4 中）。x, y は画面上の位置（CSS px）
//   {t:'move', x, y}             ボタンを押したままの移動
//   {t:'scroll', dx, dy, x, y}   2 本指の中心の移動量（CSS px、前回から）。x, y は中心
//   {t:'viewStart'}              拡大・表示位置の移動の開始
//   {t:'view', ratio, cx0, cy0, dx, dy}  開始時からの距離の比（表示位置の移動では 1）、開始時の中心、中心の移動量
//   {t:'reset', reason}          取りこぼしなどで状態を初めに戻した
//
// ブラウザから <script> で読み込むと window.Y2Touch、Node から require すると module.exports になる（単体テスト用）。
(function (root) {
  'use strict';

  const TAP_SLOP = 10;          // CSS px：これ以内の移動はタップ（ドラッグにしない）
  const LONG_PRESS_MS = 500;    // 長押し（右クリック）
  const DOUBLE_TAP_MS = 300;    // 前のタップで指を離してから、次に触れるまで（ダブルタップ）
  const DOUBLE_TAP_SLOP = 30;   // CSS px：前のタップの位置からのずれ（ダブルタップ）
  const MULTI_TAP_MS = 400;     // 2 本・3 本指のタップとみなす、最初に触れてから最後に離すまでの時間
  const PINCH_RATIO = 0.12;     // 指の間の距離がこの割合を超えて変わればピンチ
  const SCROLL_SLOP = 12;       // CSS px：指の中心がこれを超えて動けばスクロール（3 本指なら表示位置の移動）

  const LEFT = 1, RIGHT = 2, MIDDLE = 4;

  // opts: { emit(action), now() → ms, setTimer(fn, ms) → id, clearTimer(id), log(msg)? }
  function createRecognizer(opts) {
    const emit = opts.emit;
    const now = opts.now || (() => Date.now());
    const setTimer = opts.setTimer || ((fn, ms) => setTimeout(fn, ms));
    const clearTimer = opts.clearTimer || ((id) => clearTimeout(id));

    const touches = new Map(); // pointerId → {x, y, x0, y0}
    let mode = 'idle';         // idle | pending | drag | dtap | long | multi | scroll | view | done
    let held = 0;              // 送った押下（ボタンのビット）
    let t0 = 0;                // 最初の指が触れた時刻
    let maxTouches = 0;
    let longTimer = null;
    let lastTap = null;        // {t, x, y}：前のタップ（ダブルタップの判定用）
    let base = null;           // 2 本以上のとき：{cx, cy, d}（基準の中心と距離）
    let lastC = null;          // スクロール：前回の中心
    let first = null;          // 1 本指：{id, x, y}（触れた位置）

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

    function stopLong() {
      if (longTimer !== null) { clearTimer(longTimer); longTimer = null; }
    }

    // 押しているボタンを離して、指をすべて離すまで何もしない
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
      held = 0; // 呼び出し側が release_all で離す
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

    function down(id, x, y, isPrimary) {
      if (touches.size > 0 && isPrimary) resetAll('stale pointer'); // 取りこぼした指が残っている
      if (touches.has(id)) return;
      touches.set(id, { x, y, x0: x, y0: y });
      const n = touches.size;
      maxTouches = Math.max(maxTouches, n);
      if (n === 1) {
        t0 = now();
        maxTouches = 1;
        first = { id, x, y };
        const tm = now();
        if (lastTap && tm - lastTap.t <= DOUBLE_TAP_MS && Math.hypot(x - lastTap.x, y - lastTap.y) <= DOUBLE_TAP_SLOP) {
          // ダブルタップの 2 回目：1 回目の位置に、触れた時点で押下を送る（動かせばダブルクリックからのドラッグ）
          mode = 'dtap';
          first = { id, x: lastTap.x, y: lastTap.y };
          setButtons(LEFT, lastTap.x, lastTap.y);
          return;
        }
        lastTap = null;
        mode = 'pending';
        longTimer = setTimer(() => {
          longTimer = null;
          if (mode !== 'pending') return;
          mode = 'long';
          click(RIGHT, first.x, first.y);
        }, LONG_PRESS_MS);
        return;
      }
      // 2 本目以降
      switch (mode) {
        case 'pending':
          stopLong();
          mode = 'multi';
          setBase();
          break;
        case 'multi':
          setBase(); // 3 本目：基準を取り直す（ピンチ・スクロールはまだ決まっていない）
          break;
        case 'drag':
        case 'dtap': {
          const p = touches.get(first.id) || { x, y };
          abandon(p.x, p.y);
          break;
        }
        default:
          abandon(x, y); // long・scroll・view・done：指の数が変わったら、離すまで何もしない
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
            setButtons(LEFT, p.x0, p.y0); // 触れた位置で押してから動かす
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
              mode = 'view'; // 3 本指のドラッグ：表示位置の移動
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

    function up(id, x, y, cancelled) {
      const p = touches.get(id);
      if (!p) return;
      if (!cancelled) { p.x = x; p.y = y; }
      const multiC = touches.size >= 2 && base ? { x: base.cx, y: base.cy } : null;
      touches.delete(id);
      const tm = now();
      if (cancelled) {
        // 取り消し：押しているボタンを離し、クリックは送らない
        abandon(p.x, p.y);
      } else {
        switch (mode) {
          case 'pending':
            stopLong();
            click(LEFT, p.x0, p.y0);
            lastTap = { t: tm, x: p.x0, y: p.y0 };
            mode = 'idle';
            break;
          case 'dtap':
            setButtons(0, first.x, first.y);
            // 3 回目のタップも同じ位置に重ねられるよう、続けて判定する（トリプルクリック）
            lastTap = Math.hypot(p.x - first.x, p.y - first.y) <= DOUBLE_TAP_SLOP ? { t: tm, x: first.x, y: first.y } : null;
            mode = 'idle';
            break;
          case 'drag':
            setButtons(0, p.x, p.y);
            mode = 'idle';
            break;
          case 'multi':
            // 最後の指を離した時点で、短ければ 2 本・3 本指のタップ
            if (touches.size === 0) {
              if (tm - t0 <= MULTI_TAP_MS && multiC) {
                if (maxTouches === 2) click(RIGHT, multiC.x, multiC.y);
                else if (maxTouches === 3) click(MIDDLE, multiC.x, multiC.y);
              }
            } else if (multiC) {
              // 1 本ずつ離している途中：残りの指で基準を取り直すと誤判定するので、タップかどうかだけを待つ
              base = { cx: multiC.x, cy: multiC.y, d: base.d };
              mode = 'multiUp';
            }
            break;
          case 'multiUp':
            if (touches.size === 0 && tm - t0 <= MULTI_TAP_MS && base) {
              if (maxTouches === 2) click(RIGHT, base.cx, base.cy);
              else if (maxTouches === 3) click(MIDDLE, base.cx, base.cy);
            }
            break;
          case 'scroll':
          case 'view':
            if (touches.size > 0) mode = 'done'; // 指の数が変わった
            break;
          default:
        }
      }
      if (touches.size === 0) {
        stopLong();
        if (held) setButtons(0, p.x, p.y); // 念のため（ここで押したままになることはない）
        mode = 'idle';
        base = null;
        lastC = null;
      }
    }

    return {
      down,
      move,
      up: (id, x, y) => up(id, x, y, false),
      cancel: (id) => up(id, 0, 0, true),
      reset: () => resetAll(null),
      get mode() { return mode; },
      get count() { return touches.size; },
      get held() { return held; },
    };
  }

  const api = { createRecognizer, TAP_SLOP, LONG_PRESS_MS, DOUBLE_TAP_MS, DOUBLE_TAP_SLOP, MULTI_TAP_MS, PINCH_RATIO, SCROLL_SLOP };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Touch = api;
})(typeof window !== 'undefined' ? window : this);
