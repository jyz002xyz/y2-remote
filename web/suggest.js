// Word suggestions for the own keyboard of the notebook layout (E1, 2026-12-22): the strip above the keyboard shows
// up to three words for the word being typed (corrections of typing mistakes and completions); tapping one replaces
// the word (Backspace for each character typed, then the word and a space). Nothing is replaced by itself.
//
// Everything runs in the page: the dictionary (web/dict/en.<fingerprint>.txt, from SCOWL and Google Books Ngram
// counts; NOTICE) is served by the gateway, and learned words stay in the device's localStorage. Typed text is never
// sent anywhere for this.
//
// Pure functions (unit tests in web/test/suggest.test.js); app.js draws the strip and sends the keys.
// Loaded with <script> it defines window.Y2Suggest; required from Node it sets module.exports.
(function (root) {
  'use strict';

  const MAX_SUGGESTIONS = 3;
  const MAX_WORD = 24;        // longer "words" are not looked up (and not learned)
  const MAX_DIST = 2;         // corrections at most this far from the typed word (weighted edits, below)
  const DIST_WEIGHT = 2.6;    // score per unit of distance (the score is log10 of the word's count)
  const COMPLETE_COST = 0.9;  // a completion against a correction: this much score, plus a little per extra letter
  const COMPLETE_PER_CHAR = 0.12;
  const KNOWN_PENALTY = 1.0;  // a correction of a word that is in the dictionary: this much less score
  const LEARN_MAX = 1000;     // learned words kept on the device at most (the least used are dropped)
  const MAX_HELD = 50;        // finished words held back in a line that is not known to be a sentence
  const LEARN_MIN_COUNT = 2; // a learned word that is not in the dictionary is suggested after this many uses

  // The letters a word has (one bit each). An edit changes at most two bits of the difference of two words' masks, and
  // the cheapest letter edit costs 0.6, so words whose masks differ in more than MASK_BITS bits are too far apart to
  // be worth the full comparison
  const MASK_BITS = 6;
  function letterMask(lw) {
    let m = 0;
    for (let i = 0; i < lw.length; i++) {
      const c = lw.charCodeAt(i) - 97;
      if (c >= 0 && c < 26) m |= 1 << c;
    }
    return m;
  }
  function bits(x) {
    x -= (x >>> 1) & 0x55555555;
    x = (x & 0x33333333) + ((x >>> 2) & 0x33333333);
    return (((x + (x >>> 4)) & 0x0f0f0f0f) * 0x01010101) >>> 24;
  }

  // ---- the dictionary ----
  // Text: lines "word<TAB>score", score = round(10 * log10(count)); lines starting with '#' are comments.
  // Returns { size, byLen: Map(length -> [entry]), byLower: Map(lower -> entry[]), sorted: [entry] (by lower) }
  // where an entry is { w, lw, s } (s in log10 units)
  function parseDict(text) {
    const byLen = new Map();
    const byFirst = new Map(); // first letter + length -> [entry] (where corrections are looked for)
    const byLower = new Map();
    const all = [];
    for (const line of String(text || '').split('\n')) {
      if (!line || line[0] === '#') continue;
      const tab = line.indexOf('\t');
      if (tab <= 0) continue;
      const w = line.slice(0, tab);
      const s = parseInt(line.slice(tab + 1), 10);
      if (!/^[A-Za-z][A-Za-z']*$/.test(w) || !(s >= 0) || w.length > MAX_WORD) continue;
      const lw = w.toLowerCase();
      const e = { w, lw, s: s / 10, mask: letterMask(lw) };
      all.push(e);
      if (!byLen.has(e.lw.length)) byLen.set(e.lw.length, []);
      byLen.get(e.lw.length).push(e);
      const fk = e.lw[0] + e.lw.length;
      if (!byFirst.has(fk)) byFirst.set(fk, []);
      byFirst.get(fk).push(e);
      if (!byLower.has(e.lw)) byLower.set(e.lw, []);
      byLower.get(e.lw).push(e);
    }
    const sorted = all.slice().sort((a, b) => (a.lw < b.lw ? -1 : a.lw > b.lw ? 1 : b.s - a.s));
    return { size: all.length, byLen, byFirst, byLower, sorted };
  }

  // The first letters a correction of typed may start with: its own first letter, the keys next to it, and its second
  // letter (the first two swapped: "hte" -> "the")
  function firstLetters(lt) {
    const out = new Set([lt[0]]);
    if (lt.length > 1) out.add(lt[1]);
    for (const c of Object.keys(POS)) if (near(lt[0], c)) out.add(c);
    return out;
  }

  // ---- distance ----
  // Weighted edit distance between two lower-case words (restricted Damerau-Levenshtein): a key next to the intended
  // one costs less than any other letter, so do a doubled or dropped repeated letter, a swap of two letters and a
  // missing apostrophe ("dont" -> "don't"). Stops early (returns Infinity) once it cannot stay within max
  const ROWS = ['qwertyuiop', 'asdfghjkl', 'zxcvbnm'];
  const ROW_SHIFT = [0, 0.25, 0.75];
  const POS = {};
  ROWS.forEach((r, y) => [...r].forEach((c, x) => { POS[c] = { x: x + ROW_SHIFT[y], y }; }));
  function near(a, b) {
    const p = POS[a], q = POS[b];
    if (!p || !q) return false;
    return Math.abs(p.y - q.y) <= 1 && Math.abs(p.x - q.x) <= 1.01 && a !== b;
  }
  // inserting c into the typed word between prev and next (c is in the dictionary word, not in the typed one)
  function insCost(c, prev, next) { return c === "'" ? 0.3 : (c === prev || c === next) ? 0.6 : 1; }
  // deleting c from the typed word (typed but not in the dictionary word)
  function delCost(c, prev, next) { return c === "'" ? 0.5 : (c === prev || c === next) ? 0.6 : 1; }
  // three rows reused by every call (the page runs one at a time)
  const ROW_LEN = MAX_WORD + MAX_DIST + 8;
  let rowA = new Float64Array(ROW_LEN), rowB = new Float64Array(ROW_LEN), rowC = new Float64Array(ROW_LEN);
  function distance(typed, word, max) {
    const a = typed, b = word, n = a.length, m = b.length;
    if (Math.abs(n - m) > max + 1 || m + 1 > ROW_LEN) return Infinity;
    let prev2 = rowA, prev = rowB, cur = rowC;
    prev[0] = 0;
    for (let j = 1; j <= m; j++) prev[j] = prev[j - 1] + insCost(b[j - 1], b[j - 2], a[0]);
    for (let i = 1; i <= n; i++) {
      const ai = a[i - 1], ap = a[i - 2];
      cur[0] = prev[0] + delCost(ai, ap, b[0]);
      let best = cur[0];
      for (let j = 1; j <= m; j++) {
        const bj = b[j - 1];
        let d = prev[j - 1] + (ai === bj ? 0 : near(ai, bj) ? 0.6 : 1);
        const del = prev[j] + delCost(ai, ap, bj);
        if (del < d) d = del;
        const ins = cur[j - 1] + insCost(bj, b[j - 2], ai);
        if (ins < d) d = ins;
        if (i > 1 && j > 1 && ai === b[j - 2] && ap === bj && ai !== ap && prev2[j - 2] + 0.7 < d) d = prev2[j - 2] + 0.7;
        cur[j] = d;
        if (d < best) best = d;
      }
      if (best > max) return Infinity;
      const t = prev2; prev2 = prev; prev = cur; cur = t;
    }
    return prev[m] <= max ? prev[m] : Infinity;
  }

  // ---- case ----
  // The suggestion follows the typed word's case: "Teh" -> "The", "TEH" -> "THE"; a word written with capitals in the
  // dictionary (a name, "I") keeps them
  function withCase(typed, word) {
    if (typed.length > 1 && typed === typed.toUpperCase() && typed !== typed.toLowerCase()) return word.toUpperCase();
    if (/^[A-Z]/.test(typed) && /^[a-z]/.test(word)) return word[0].toUpperCase() + word.slice(1);
    return word;
  }

  // ---- learned words ----
  // learned: { lower-case word -> { w, n } } (the form last used and how many times). Kept in localStorage by app.js
  function learnedScore(entry) { return Math.min(7, 3.5 + 0.4 * entry.n); }

  // learn returns the map with word counted once more (a new object; the least used words dropped past LEARN_MAX).
  // Only words of letters and apostrophes, 2 to MAX_WORD long
  function learn(learned, word) {
    const out = Object.assign({}, learned || {});
    if (typeof word !== 'string' || word.length < 2 || word.length > MAX_WORD || !/^[A-Za-z][A-Za-z']*$/.test(word)) return out;
    const lw = word.toLowerCase();
    const e = Object.hasOwn(out, lw) ? out[lw] : null;
    out[lw] = { w: word, n: Math.min(1e6, (e ? e.n : 0) + 1) };
    const keys = Object.keys(out);
    if (keys.length > LEARN_MAX) {
      keys.sort((x, y) => out[x].n - out[y].n);
      for (const k of keys.slice(0, keys.length - LEARN_MAX)) if (k !== lw) delete out[k];
    }
    return out;
  }

  // parseLearned reads what app.js stored (anything unexpected gives an empty map)
  function parseLearned(text) {
    try {
      const o = JSON.parse(text || '{}');
      const out = {};
      if (!o || typeof o !== 'object' || Array.isArray(o)) return {};
      for (const [k, v] of Object.entries(o)) {
        if (v && typeof v.w === 'string' && v.w.toLowerCase() === k && /^[A-Za-z][A-Za-z']*$/.test(v.w) && v.w.length <= MAX_WORD && v.n >= 1) {
          out[k] = { w: v.w, n: Math.min(1e6, Math.floor(v.n)) };
        }
      }
      return out;
    } catch (_) {
      return {};
    }
  }

  // ---- suggestions ----
  // suggest returns up to MAX_SUGGESTIONS words for typed (the word typed so far): [{ word, kind: 'correct' |
  // 'complete' }], best first. A known word gets completions only (or its capitalized form); an unknown one gets
  // corrections and completions together
  function suggest(dict, typed, learned) {
    if (!dict || typeof typed !== 'string' || typed.length === 0 || typed.length > MAX_WORD || !/^[A-Za-z][A-Za-z']*$/.test(typed)) return [];
    learned = Object.assign(Object.create(null), learned); // "constructor" is a word, not a property
    const lt = typed.toLowerCase();
    const cands = new Map(); // word -> { word, kind, score }
    const add = (word, kind, score) => {
      if (word === typed) return;
      const c = cands.get(word);
      if (!c || c.score < score) cands.set(word, { word, kind, score });
    };
    const entriesOf = (lw) => {
      const out = (dict.byLower.get(lw) || []).map((e) => ({ w: e.w, s: e.s + (learned[lw] ? 0.3 * Math.min(10, learned[lw].n) : 0) }));
      const l = learned[lw];
      if (!out.length && l && l.n >= LEARN_MIN_COUNT) out.push({ w: l.w, s: learnedScore(l) });
      return out;
    };
    const exact = entriesOf(lt);
    const known = exact.some((e) => e.w === typed || e.w.toLowerCase() === e.w || (/^[A-Z]/.test(typed) && e.w.slice(1) === typed.slice(1)));
    if (!known) for (const e of exact) add(e.w, 'correct', e.s - 0.2); // only the case differs ("monday" -> "Monday")

    // completions: words that start with the typed word (dictionary, then learned)
    if (lt.length >= 1) {
      const list = dict.sorted;
      let lo = 0, hi = list.length;
      while (lo < hi) { const mid = (lo + hi) >> 1; if (list[mid].lw < lt) lo = mid + 1; else hi = mid; }
      const best = [];
      for (let i = lo; i < list.length && list[i].lw.startsWith(lt); i++) {
        const e = list[i];
        if (e.lw.length === lt.length) continue;
        best.push(e);
      }
      best.sort((p, q) => q.s - p.s);
      for (const e of best.slice(0, 8)) {
        const s = e.s + (learned[e.lw] ? 0.3 * Math.min(10, learned[e.lw].n) : 0);
        add(e.w, 'complete', s - COMPLETE_COST - COMPLETE_PER_CHAR * (e.lw.length - lt.length));
      }
      for (const [lw, l] of Object.entries(learned)) {
        if (lw.length > lt.length && lw.startsWith(lt) && l.n >= LEARN_MIN_COUNT && !dict.byLower.has(lw)) {
          add(l.w, 'complete', learnedScore(l) - COMPLETE_COST - COMPLETE_PER_CHAR * (lw.length - lt.length));
        }
      }
    }

    // corrections: words within MAX_DIST weighted edits (one letter is too short to correct). A known word gets them
    // too, but only when they are much more common ("cant" -> "can't", "fro" -> "for")
    if (lt.length >= 2) {
      const penalty = known ? KNOWN_PENALTY : 0;
      const tm = letterMask(lt);
      for (const f of firstLetters(lt)) {
        for (let len = Math.max(1, lt.length - MAX_DIST); len <= lt.length + MAX_DIST; len++) {
          for (const e of dict.byFirst.get(f + len) || []) {
            if (bits(tm ^ e.mask) > MASK_BITS) continue;
            const d = distance(lt, e.lw, MAX_DIST);
            if (d === Infinity || d === 0) continue;
            add(e.w, 'correct', e.s + (learned[e.lw] ? 0.3 * Math.min(10, learned[e.lw].n) : 0) - DIST_WEIGHT * d - penalty);
          }
        }
      }
      for (const [lw, l] of Object.entries(learned)) {
        if (l.n < LEARN_MIN_COUNT || dict.byLower.has(lw) || Math.abs(lw.length - lt.length) > MAX_DIST) continue;
        const d = distance(lt, lw, MAX_DIST);
        if (d !== Infinity && d > 0) add(l.w, 'correct', learnedScore(l) - DIST_WEIGHT * d);
      }
    }

    const out = [];
    const seen = new Set();
    for (const c of [...cands.values()].sort((p, q) => q.score - p.score)) {
      const word = withCase(typed, c.word);
      if (word === typed || seen.has(word)) continue;
      seen.add(word);
      out.push({ word, kind: c.kind });
      if (out.length >= MAX_SUGGESTIONS) break;
    }
    return out;
  }

  // isKnown: whether a word is in the dictionary (any case) or learned enough (used for learning decisions and tests)
  function isKnown(dict, word, learned) {
    const lw = String(word || '').toLowerCase();
    if (dict && dict.byLower.has(lw)) return true;
    const l = learned && Object.hasOwn(learned, lw) && learned[lw];
    return !!(l && l.n >= LEARN_MIN_COUNT);
  }

  // ---- the word being typed ----
  // createTracker keeps the word typed on the own keyboard since the last break. Only characters the page itself sent
  // are in it; anything else that may move the host's caret or change its text ends the word (clear). The page cannot
  // see the host's text, so a word it does not know about is never touched.
  //
  // It also decides which words may be learned. A password or passphrase may be typed where the host cannot tell (a
  // terminal), so words are held back until the line has proved to be a sentence: a word, a punctuation mark and a
  // space. Enter, Tab and whatever clears the word drop the words held back
  function createTracker() {
    let word = '';
    let apart = true; // the word began after a space or at the start, not in the middle of other characters
    let held = [];    // finished words of this line, not known to be of a sentence yet
    let marked = '';  // the word before the punctuation marks just typed; it counts once a space follows them
    let mark = false; // the last character was the first punctuation mark after a word
    let sentence = false;
    const endLine = () => { held = []; marked = ''; mark = false; sentence = false; };
    return {
      word: () => word,
      // a character sent from the own keyboard: letters and apostrophes add to the word; anything else ends it ('' is
      // Enter or Tab). Returns the words that may be learned now. A word with digits or other symbols next to it is
      // never one of them
      char(ch) {
        if (typeof ch === 'string' && /^[A-Za-z']$/.test(ch) && (word !== '' || ch !== "'")) {
          if (word.length < MAX_WORD + 1) word += ch;
          marked = '';
          mark = false;
          return [];
        }
        const punct = /^[.,!?;:]$/.test(ch);
        const ended = apart && (punct || ch === ' ') ? word : '';
        word = '';
        apart = ch === ' ' || ch === '';
        if (ch === '') { endLine(); return []; }
        if (ch === ' ') {
          const w = ended || marked;
          if (w && held.length < MAX_HELD) held.push(w);
          marked = '';
          if (mark) sentence = true;
        } else marked = punct ? ended || marked : '';
        mark = ended !== '' && punct;
        if (!sentence) return [];
        const out = held;
        held = [];
        return out;
      },
      // the word was replaced by the chosen one and a space: it counts like a typed one
      replaced(chosen) {
        word = apart ? chosen : '';
        return this.char(' ');
      },
      // Backspace from the own keyboard: one character less (nothing known before the word)
      back() { word = word.slice(0, -1); marked = ''; mark = false; },
      clear() { word = ''; apart = true; endLine(); },
      // drops the words held back but not the word being typed (learning was turned on or off, or the words forgotten)
      dropHeld: endLine,
    };
  }

  // replacement: what to send to replace the typed word by the chosen one: the number of Backspaces and the text
  // (the word and a space)
  function replacement(typed, chosen) {
    return { backspaces: [...typed].length, text: chosen + ' ' };
  }

  const api = { MAX_SUGGESTIONS, MAX_WORD, MAX_DIST, LEARN_MAX, LEARN_MIN_COUNT, parseDict, distance, withCase, learn,
    parseLearned, suggest, isKnown, createTracker, replacement };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Suggest = api;
})(typeof window !== 'undefined' ? window : this);
