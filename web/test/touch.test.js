// web/touch.js（タッチ操作の判定）の単体テスト。実行: node --test web/test/*.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const T = require('../touch.js');

// 時刻とタイマーを手で進める判定器
function setup() {
  const out = [];
  let t = 1000;
  const timers = new Map();
  let nextId = 1;
  const r = T.createRecognizer({
    emit: (a) => out.push(a),
    now: () => t,
    setTimer: (fn, ms) => { const id = nextId++; timers.set(id, { fn, at: t + ms }); return id; },
    clearTimer: (id) => timers.delete(id),
  });
  const advance = (ms) => {
    t += ms;
    for (const [id, tm] of [...timers]) {
      if (tm.at <= t) { timers.delete(id); tm.fn(); }
    }
  };
  const buttons = () => out.filter((a) => a.t === 'button').map((a) => `${a.b}@${Math.round(a.x)},${Math.round(a.y)}`);
  return { r, out, advance, buttons };
}

test('1 本指のタップ：離した時点で左クリック（触れた位置）', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true);
  assert.deepEqual(buttons(), [], '触れた時点では送らない');
  advance(80);
  r.move(1, 104, 103); // TAP_SLOP 以内
  r.up(1, 104, 103);
  assert.deepEqual(buttons(), ['1@100,100', '0@100,100']);
  assert.equal(r.held, 0);
});

test('1 本指のダブルタップ：2 回目は触れた時点で 1 回目の位置に押下', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true); advance(60); r.up(1, 100, 100);
  advance(120);
  r.down(2, 112, 95, true); // 30px 以内のずれ
  assert.deepEqual(buttons(), ['1@100,100', '0@100,100', '1@100,100'], '2 回目の押下は触れた時点・1 回目の位置');
  advance(60);
  r.up(2, 112, 95);
  assert.deepEqual(buttons().slice(3), ['0@100,100']);
});

test('ダブルタップの間隔が長い・離れていると、別々のタップ', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true); advance(60); r.up(1, 100, 100);
  advance(T.DOUBLE_TAP_MS + 50);
  r.down(2, 100, 100, true);
  assert.equal(buttons().length, 2, '時間切れ：触れた時点では送らない');
  r.up(2, 100, 100);
  r.down(3, 200, 200, true); // 間隔は短いが離れている
  assert.equal(buttons().length, 4);
  r.up(3, 200, 200);
  assert.deepEqual(buttons().slice(4), ['1@200,200', '0@200,200']);
});

test('1 本指のドラッグ：動き始めた時点で触れた位置に押下、離した位置で解放', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 100, true);
  r.move(1, 100, 120);
  assert.deepEqual(buttons(), ['1@100,100']);
  r.move(1, 100, 150);
  r.up(1, 100, 160);
  assert.deepEqual(buttons(), ['1@100,100', '0@100,160']);
  assert.equal(out.filter((a) => a.t === 'move').length, 2);
});

test('長押し：右クリック。その後の移動や離しでは何も送らない', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 50, 60, true);
  advance(T.LONG_PRESS_MS - 1);
  assert.deepEqual(buttons(), []);
  advance(2);
  assert.deepEqual(buttons(), ['2@50,60', '0@50,60']);
  r.move(1, 90, 90);
  r.up(1, 90, 90);
  assert.equal(buttons().length, 2);
});

test('2 本指のタップ：最後の指を離した時点で右クリック（指の中心）', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true);
  r.down(2, 200, 100, false);
  advance(100);
  r.up(1, 100, 100);
  assert.deepEqual(buttons(), [], '1 本目を離した時点では送らない');
  r.up(2, 200, 100);
  assert.deepEqual(buttons(), ['2@150,100', '0@150,100']);
});

test('3 本指のタップ：中クリック', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true);
  r.down(2, 200, 100, false);
  r.down(3, 150, 200, false);
  advance(100);
  r.up(1, 100, 100); r.up(2, 200, 100); r.up(3, 150, 200);
  assert.deepEqual(buttons(), ['4@150,133', '0@150,133']);
});

test('2 本・3 本指でも長く触れていればタップにしない', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true);
  r.down(2, 200, 100, false);
  advance(T.MULTI_TAP_MS + 50);
  r.up(1, 100, 100); r.up(2, 200, 100);
  assert.deepEqual(buttons(), []);
});

test('2 本指のドラッグ：スクロール（中心の移動量）。途中で指の間が広がっても拡大にしない', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 300, true);
  r.down(2, 200, 300, false);
  r.move(1, 100, 285); r.move(2, 200, 285); // 中心が 15px 上へ
  r.move(1, 100, 250); r.move(2, 240, 250); // 指の間が 40% 広がる（決まった後なので無視）
  r.up(1, 100, 250); r.up(2, 240, 250);
  const sc = out.filter((a) => a.t === 'scroll');
  assert.ok(sc.length >= 2);
  const total = sc.reduce((s, a) => s + a.dy, 0);
  assert.equal(Math.round(total), -50, '中心の縦の移動の合計（300→250）');
  assert.equal(out.filter((a) => a.t === 'view' || a.t === 'viewStart').length, 0);
  assert.deepEqual(buttons(), []);
});

test('ピンチ：拡大の比。途中で中心が流れてもスクロールにしない', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 300, true);
  r.down(2, 200, 300, false);
  r.move(2, 220, 300); // 距離 100→120（20%）
  assert.equal(out.filter((a) => a.t === 'viewStart').length, 1);
  r.move(1, 100, 380); r.move(2, 300, 380); // 中心が大きく動く
  const v = out.filter((a) => a.t === 'view').pop();
  assert.ok(Math.abs(v.ratio - 2) < 1e-9, `比 ${v.ratio}`);
  assert.equal(v.cx0, 150);
  assert.equal(v.dy, 80);
  assert.equal(out.filter((a) => a.t === 'scroll').length, 0);
  r.up(1, 100, 380); r.up(2, 300, 380);
  assert.deepEqual(buttons(), []);
});

test('3 本指のドラッグ：表示位置の移動（比は 1）', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 100, true); r.down(2, 200, 100, false); r.down(3, 150, 200, false);
  for (const [id, x, y] of [[1, 100, 130], [2, 200, 130], [3, 150, 230]]) r.move(id, x, y);
  const v = out.filter((a) => a.t === 'view').pop();
  assert.equal(v.ratio, 1);
  assert.equal(Math.round(v.dy), 30);
  r.up(1, 0, 0); r.up(2, 0, 0); r.up(3, 0, 0);
  assert.deepEqual(buttons(), []);
});

test('ドラッグ中に 2 本目が触れたら、左ボタンを離して、指をすべて離すまで何もしない', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 100, true);
  r.move(1, 100, 140);
  assert.equal(r.held, 1);
  r.down(2, 300, 300, false);
  assert.equal(r.held, 0);
  assert.deepEqual(buttons(), ['1@100,100', '0@100,140']);
  r.move(1, 100, 200); r.move(2, 300, 400);
  r.up(2, 300, 400); r.up(1, 100, 200);
  assert.deepEqual(buttons(), ['1@100,100', '0@100,140'], 'その後は何も送らない');
  assert.equal(out.filter((a) => a.t === 'scroll').length, 0);
  // 次のタップは普通に効く
  r.down(3, 50, 50, true); r.up(3, 50, 50);
  assert.deepEqual(buttons().slice(2), ['1@50,50', '0@50,50']);
});

test('ダブルタップからのドラッグ中に 2 本目：離して終わり', () => {
  const { r, advance } = setup();
  r.down(1, 100, 100, true); advance(50); r.up(1, 100, 100); advance(100);
  r.down(2, 100, 100, true);
  assert.equal(r.held, 1);
  r.down(3, 200, 200, false);
  assert.equal(r.held, 0);
});

test('取りこぼした指が残っていると、次の最初の指（isPrimary）で初めに戻す', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 100, true);
  r.move(1, 100, 150); // ドラッグ中（左ボタンを押している）に、pointerup を取りこぼした
  r.down(7, 300, 300, true);
  assert.deepEqual(out.filter((a) => a.t === 'reset').map((a) => a.reason), ['stale pointer']);
  assert.equal(r.held, 0, '押下は呼び出し側の release_all で離す');
  r.up(7, 300, 300);
  assert.deepEqual(buttons().slice(1), ['1@300,300', '0@300,300']);
  assert.equal(r.count, 0);
});

test('pointercancel：押しているボタンを離し、クリックは送らない', () => {
  const { r, buttons } = setup();
  r.down(1, 100, 100, true);
  r.cancel(1);
  assert.deepEqual(buttons(), [], 'タップの途中の取り消しではクリックしない');
  r.down(2, 100, 100, true);
  r.move(2, 100, 140);
  r.cancel(2);
  assert.deepEqual(buttons(), ['1@100,100', '0@100,140']);
  assert.equal(r.held, 0);
  assert.equal(r.mode, 'idle');
});

test('2 本指のスクロール中に 1 本離すと、残りの指では何もしない', () => {
  const { r, out, buttons } = setup();
  r.down(1, 100, 300, true); r.down(2, 200, 300, false);
  r.move(1, 100, 280); r.move(2, 200, 280);
  const n = out.filter((a) => a.t === 'scroll').length;
  r.up(1, 100, 280);
  r.move(2, 200, 100);
  assert.equal(out.filter((a) => a.t === 'scroll').length, n);
  r.up(2, 200, 100);
  assert.deepEqual(buttons(), []);
});

test('reset：状態を初めに戻す（ページが隠れたときなど）', () => {
  const { r, advance, buttons } = setup();
  r.down(1, 100, 100, true);
  r.reset();
  advance(T.LONG_PRESS_MS + 10);
  assert.deepEqual(buttons(), [], '長押しのタイマーも止まる');
  assert.equal(r.count, 0);
});
