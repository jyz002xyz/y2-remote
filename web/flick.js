// The 12-key (flick) layout of the own keyboard's Japanese input (J2, 2026-12-23). window.Y2Flick (and module.exports
// for the unit tests). A kana key types its first kana when tapped, and the others when the finger moves at least
// FLICK_PX left, up, right or down before it lifts (the larger of the two movements decides). The ゛゜小 key changes
// the kana before it in turn (か → が → か, は → ば → ぱ → は, つ → っ → づ → つ, や → ゃ → や, ...). The kana go into the
// reading of the Japanese input (web/romaji.js) and are converted like the romaji ones (app.js).
(function (root) {
  'use strict';

  const FLICK_PX = 20;
  const DIRS = ['c', 'l', 'u', 'r', 'd']; // the order of a key's kana: center, left, up, right, down

  // dir: the direction of a finger that moved (dx, dy) since it touched ('c' below FLICK_PX)
  function dir(dx, dy, min) {
    const m = min === undefined ? FLICK_PX : min;
    if (Math.max(Math.abs(dx), Math.abs(dy)) < m) return 'c';
    if (Math.abs(dx) >= Math.abs(dy)) return dx < 0 ? 'l' : 'r';
    return dy < 0 ? 'u' : 'd';
  }

  // The kana keys: their kana in the order of DIRS ('' : nothing in that direction)
  const KANA = {
    a: 'あいうえお', ka: 'かきくけこ', sa: 'さしすせそ', ta: 'たちつてと', na: 'なにぬねの',
    ha: 'はひふへほ', ma: 'まみむめも', ya: ['や', '「', 'ゆ', '」', 'よ'], ra: 'らりるれろ',
    wa: ['わ', 'を', 'ん', 'ー', ''], pu: ['、', '。', '？', '！', '…'],
  };
  const chars = (id) => (typeof KANA[id] === 'string' ? [...KANA[id]] : KANA[id]);

  // the character a kana key types for a direction ('' when it has none there)
  function charOf(id, d) {
    const c = chars(id);
    if (!c) return '';
    return c[DIRS.indexOf(d)] || '';
  }

  // The cycles of the ゛゜小 key
  const CYCLES = ['かが', 'きぎ', 'くぐ', 'けげ', 'こご', 'さざ', 'しじ', 'すず', 'せぜ', 'そぞ', 'ただ', 'ちぢ', 'つっづ',
    'てで', 'とど', 'はばぱ', 'ひびぴ', 'ふぶぷ', 'へべぺ', 'ほぼぽ', 'あぁ', 'いぃ', 'うぅゔ', 'えぇ', 'おぉ', 'やゃ', 'ゆゅ',
    'よょ', 'わゎ'].map((s) => [...s]);
  const NEXT = new Map();
  for (const c of CYCLES) c.forEach((ch, i) => NEXT.set(ch, c[(i + 1) % c.length]));

  // cycle: the next form of a kana ('' when it has none)
  function cycle(ch) { return NEXT.get(ch) || ''; }

  // rows: the 12-key layout, four rows of five keys. A key is { id, label, w, kind, ... } as in Y2SoftKeys.padKeys:
  //   kind 'kana' (id of KANA; label: its first kana; chars: the five, for the guide), 'kmod' (゛゜小), 'key' (a code
  //   that goes as before: Backspace, Space, Enter, the arrows), 'ja' (the Japanese input switch), 'layout' (back to the
  //   QWERTY keys). label() gives the labels of the keys that are not kana (translated by app.js).
  function rows() {
    const kana = (id) => ({ id: 'f-' + id, kana: id, label: chars(id)[0], chars: chars(id), w: 1, kind: 'kana', flick: true });
    const key = (code, label, extra) => ({ id: 'f-' + code, code, label, w: 1, kind: 'key', ...extra });
    return [
      [key('ArrowLeft', '\u2190', { repeat: true }), kana('a'), kana('ka'), kana('sa'), key('Backspace', '\u232B', { repeat: true })],
      [key('ArrowRight', '\u2192', { repeat: true }), kana('ta'), kana('na'), kana('ha'), key('Space', 'Space')],
      [key('Escape', 'Esc'), kana('ma'), kana('ya'), kana('ra'), key('Enter', '\u21A9')],
      [{ id: 'ja', label: 'あ', w: 1, kind: 'ja' }, { id: 'f-mod', label: '゛゜小', w: 1, kind: 'kmod' }, kana('wa'), kana('pu'),
        { id: 'layout', label: 'ABC', w: 1, kind: 'layout' }],
    ];
  }

  const api = { FLICK_PX, DIRS, dir, charOf, cycle, rows };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Flick = api;
})(typeof window !== 'undefined' ? window : this);
