// Swipe typing on the own keyboard's QWERTY keys (E2, 2026-12-23): one finger drawn over the letters of a word gives
// the likeliest words of the English dictionary (web/suggest.js), best first. window.Y2Swipe (and module.exports for
// the unit tests).
//
// The decoder follows SHARK2 (Kristensson and Zhai, 2004) in outline, written for this project: for each word that
// starts and ends near the path's ends, the ideal path through its keys and the drawn one are compared, both as the
// same number of evenly spaced points; the points may shift against each other a little (dynamic time warping), and
// the word's frequency is added. Everything is measured in keys (one key's width across, one row's height down), so
// that wide or low keys do not matter. Nothing is sent or kept: the path lives until the finger lifts.
// How well it does: scripts/dict-en/swipe-eval.sh.
(function (root) {
  'use strict';

  const P = {
    reach: 1.6,      // the first and last letters are looked for within this many keys of the path's ends
    band: 5,         // how far the points may shift against each other
    keep: 150,      // words compared in full after the quick comparison
    dist: 5.5,       // score per key of mean distance (more for a long path, less for a short one: grow)
    grow: 0.4,
    dir: 3.5,        // score per unit of mean difference of direction (0 the same, 2 opposite)
    end: 0.8,       // score per key of distance at each end
    len: 1.2,        // score for the difference of the paths' lengths (log ratio)
    freq: 0.8,       // score per log10 of the word's count
  };
  const N = 32;            // points a path is compared with
  const Q = 8;             // and in the quick comparison
  const MAX_RATIO = 0.9;   // words whose path is longer or shorter than this (log ratio) are left out
  const MAX_POINTS = 1500; // points of a drawn path at most (the rest is ignored)
  const MAX_RESULTS = 4;

  // buildIndex: the dictionary's words by the first and the last letter of their key path. The path has a word's
  // letters without apostrophes, a repeated letter once ("too": t, o); words on one key only are left out
  function buildIndex(dict) {
    const index = { words: new Map(), layout: '' };
    for (const e of dict ? dict.sorted : []) addWord(index.words, e.w, e.lw, e.s);
    return index;
  }
  function pathOf(lw) { return lw.replace(/[^a-z]/g, '').replace(/(.)\1+/g, '$1'); }
  function addWord(words, w, lw, s) {
    const p = pathOf(lw);
    if (p.length < 2) return;
    const k = p[0] + p[p.length - 1];
    if (!words.has(k)) words.set(k, []);
    words.get(k).push({ w, lw, s, p, quick: null, len: 0 });
  }

  // resample: n evenly spaced points along a line of points, as [x0, y0, x1, y1, ...]; returns the line's length
  function resample(xy, n, out) {
    let total = 0;
    for (let i = 2; i < xy.length; i += 2) total += dist(xy[i] - xy[i - 2], xy[i + 1] - xy[i - 1]);
    const step = total / (n - 1);
    out[0] = xy[0];
    out[1] = xy[1];
    let o = 1, gone = 0, next = step;
    for (let i = 2; i < xy.length && o < n - 1; i += 2) {
      const dx = xy[i] - xy[i - 2], dy = xy[i + 1] - xy[i - 1], d = dist(dx, dy);
      while (d > 0 && o < n - 1 && gone + d >= next) {
        const t = (next - gone) / d;
        out[2 * o] = xy[i - 2] + dx * t;
        out[2 * o + 1] = xy[i - 1] + dy * t;
        o++;
        next += step;
      }
      gone += d;
    }
    for (; o < n; o++) { out[2 * o] = xy[xy.length - 2]; out[2 * o + 1] = xy[xy.length - 1]; }
    return total;
  }
  function dist(dx, dy) { return Math.sqrt(dx * dx + dy * dy); }

  // the unit direction at each of the N points (from the one before to the one after)
  function directions(a, out) {
    for (let i = 0; i < N; i++) {
      const p = Math.max(0, i - 1), q = Math.min(N - 1, i + 1);
      const dx = a[2 * q] - a[2 * p], dy = a[2 * q + 1] - a[2 * p + 1], d = dist(dx, dy) || 1;
      out[2 * i] = dx / d;
      out[2 * i + 1] = dy / d;
    }
  }

  // compare: the least mean cost of matching the points of a and b in order, each at most P.band apart (da, db: their
  // directions; dirW: the cost of a unit of difference of direction, in keys)
  let rowA = new Float64Array(N), rowB = new Float64Array(N); // reused by every call (the page runs one at a time)
  function compare(a, da, b, db, dirW) {
    let prev = rowA, cur = rowB;
    prev.fill(Infinity);
    for (let i = 0; i < N; i++) {
      const lo = Math.max(0, i - P.band), hi = Math.min(N - 1, i + P.band);
      const ax = a[2 * i], ay = a[2 * i + 1], ux = da[2 * i], uy = da[2 * i + 1];
      cur.fill(Infinity);
      for (let j = lo; j <= hi; j++) {
        let m = i === 0 && j === 0 ? 0 : prev[j];
        if (j > 0 && prev[j - 1] < m) m = prev[j - 1];
        if (j > lo && cur[j - 1] < m) m = cur[j - 1];
        cur[j] = m + dist(ax - b[2 * j], ay - b[2 * j + 1]) + dirW * (1 - ux * db[2 * j] - uy * db[2 * j + 1]);
      }
      const t = prev; prev = cur; cur = t;
    }
    return prev[N - 1] / N;
  }

  // the ideal path of a word: the centers of its keys; null when a letter has no key
  function ideal(p, keys) {
    const t = [];
    for (let i = 0; i < p.length; i++) {
      const k = keys[p[i]];
      if (!k) return null;
      t.push(k.x, k.y);
    }
    return t;
  }

  // decode returns the likeliest words for a path: [{ word, score }], best first, at most MAX_RESULTS; words with the
  // same path (to, too) are among them, the same word with and without a capital only once. points: [{ x, y }];
  // kb: { keys: { a: { x, y } (the center), ... }, w, h (one key's width and one row's height) }; learned: the learned
  // words of suggest.js ({ lower -> { w, n } })
  function decode(index, points, kb, learned) {
    if (!index || !points || points.length < 2 || !(kb.w > 0) || !(kb.h > 0)) return [];
    const xy = [];
    for (const p of points.slice(0, MAX_POINTS)) {
      const x = p.x / kb.w, y = p.y / kb.h;
      if (Number.isFinite(x) && Number.isFinite(y)) xy.push(x, y);
    }
    if (xy.length < 4) return [];
    const letters = Object.keys(kb.keys).sort();
    const keys = {};
    for (const c of letters) keys[c] = { x: kb.keys[c].x / kb.w, y: kb.keys[c].y / kb.h };
    // the words' quick points are kept until the keys move against each other
    const x0 = letters.length ? keys[letters[0]].x : 0, y0 = letters.length ? keys[letters[0]].y : 0;
    const layout = letters.map((c) => c + (keys[c].x - x0).toFixed(2) + ',' + (keys[c].y - y0).toFixed(2)).join(' ');
    if (index.layout !== layout) {
      index.layout = layout;
      for (const ws of index.words.values()) for (const w of ws) w.quick = null;
    }

    const path = new Float64Array(2 * N), pathDir = new Float64Array(2 * N), quick = new Float64Array(2 * Q);
    const length = resample(xy, N, path);
    if (!(length > 0)) return [];
    resample(xy, Q, quick);
    for (let i = 0; i < Q; i++) { quick[2 * i] -= x0; quick[2 * i + 1] -= y0; }
    directions(path, pathDir);
    const near = (x, y) => letters.map((c) => ({ c, d: dist(keys[c].x - x, keys[c].y - y) })).filter((k) => k.d <= P.reach);
    const starts = near(xy[0], xy[1]), ends = near(xy[xy.length - 2], xy[xy.length - 1]);

    learned = Object.assign(Object.create(null), learned); // "constructor" is a word, not a property
    const extra = new Map(); // learned words that are not in the dictionary (used twice or more, as in suggest.js)
    for (const [lw, l] of Object.entries(learned)) if (l.n >= 2) addWord(extra, l.w, lw, Math.min(7, 3.5 + 0.4 * l.n));

    // the quick comparison: a few points, the ends, the lengths and the frequency
    const list = [];
    const look = (w, ends2) => {
      if (!w.quick) {
        const t = ideal(w.p, keys);
        if (!t) return;
        w.quick = new Float32Array(2 * Q);
        w.len = resample(t, Q, w.quick);
        for (let i = 0; i < Q; i++) { w.quick[2 * i] -= x0; w.quick[2 * i + 1] -= y0; }
      }
      const ratio = Math.abs(Math.log((length + 0.5) / (w.len + 0.5)));
      if (ratio > MAX_RATIO) return;
      let d = 0;
      for (let i = 0; i < 2 * Q; i += 2) d += dist(quick[i] - w.quick[i], quick[i + 1] - w.quick[i + 1]);
      const l = learned[w.lw];
      const base = P.freq * (w.s + (l ? 0.3 * Math.min(10, l.n) : 0)) - P.end * ends2 - P.len * ratio;
      list.push({ w, base, q: base - 0.6 * P.dist * d / Q });
    };
    for (const s of starts) {
      for (const e of ends) {
        const words = index.words.get(s.c + e.c) || [];
        for (const w of words) look(w, s.d + e.d);
        for (const w of extra.get(s.c + e.c) || []) if (!words.some((x) => x.lw === w.lw)) look(w, s.d + e.d);
      }
    }
    list.sort((a, b) => b.q - a.q);

    const tp = new Float64Array(2 * N), td = new Float64Array(2 * N);
    const best = new Map(); // lower-case word -> { word, score }
    const distW = P.dist * Math.pow((1 + length) / 6, P.grow);
    for (const c of list.slice(0, P.keep)) {
      resample(ideal(c.w.p, keys), N, tp);
      directions(tp, td);
      const score = c.base - distW * compare(path, pathDir, tp, td, P.dir / P.dist);
      const b = best.get(c.w.lw);
      if (!b || b.score < score) best.set(c.w.lw, { word: c.w.w, score });
    }
    return [...best.values()].sort((a, b) => b.score - a.score).slice(0, MAX_RESULTS);
  }

  const api = { P, MAX_RESULTS, buildIndex, decode, pathOf };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Swipe = api;
})(typeof window !== 'undefined' ? window : this);
