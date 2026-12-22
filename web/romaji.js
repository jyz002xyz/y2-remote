// Romaji to kana for the own keyboard's Japanese input (J1, 2026-12-22). window.Y2Romaji (and module.exports for the
// unit tests). The composer keeps the kana made so far and the letters not yet made into kana ("k" of "ka").
//   nn, n' and n before a consonant: ん; a doubled consonant (kk, tt, ...): っ; xtu / ltu: っ; x or l before a vowel
//   or ya/yu/yo/wa: the small kana; "-": ー; "," and ".": 、。; other characters stay as they are.
// Also (J3, 2026-12-23): the learned pairs of a reading and the text chosen for it, and how the strip shows a reading
// whose first phrase was moved.
(function (root) {
  'use strict';

  const T = {};
  const add = (pairs) => {
    for (const p of pairs.trim().split(/\s+/)) {
      const [r, k] = p.split('=');
      T[r] = k;
    }
  };
  add(`a=あ i=い u=う e=え o=お
    ka=か ki=き ku=く ke=け ko=こ ca=か ci=し cu=く ce=せ co=こ qa=くぁ qi=くぃ qe=くぇ qo=くぉ
    sa=さ si=し shi=し su=す se=せ so=そ
    ta=た ti=ち chi=ち tu=つ tsu=つ te=て to=と
    na=な ni=に nu=ぬ ne=ね no=の
    ha=は hi=ひ hu=ふ fu=ふ he=へ ho=ほ
    ma=ま mi=み mu=む me=め mo=も
    ya=や yu=ゆ ye=いぇ yo=よ
    ra=ら ri=り ru=る re=れ ro=ろ la=ぁ li=ぃ lu=ぅ le=ぇ lo=ぉ
    wa=わ wi=うぃ we=うぇ wo=を
    ga=が gi=ぎ gu=ぐ ge=げ go=ご
    za=ざ zi=じ ji=じ zu=ず ze=ぜ zo=ぞ
    da=だ di=ぢ du=づ de=で do=ど
    ba=ば bi=び bu=ぶ be=べ bo=ぼ
    pa=ぱ pi=ぴ pu=ぷ pe=ぺ po=ぽ
    va=ゔぁ vi=ゔぃ vu=ゔ ve=ゔぇ vo=ゔぉ
    fa=ふぁ fi=ふぃ fe=ふぇ fo=ふぉ fyu=ふゅ
    kya=きゃ kyi=きぃ kyu=きゅ kye=きぇ kyo=きょ
    sya=しゃ syu=しゅ sye=しぇ syo=しょ sha=しゃ shu=しゅ she=しぇ sho=しょ
    tya=ちゃ tyu=ちゅ tye=ちぇ tyo=ちょ cha=ちゃ chu=ちゅ che=ちぇ cho=ちょ cya=ちゃ cyu=ちゅ cye=ちぇ cyo=ちょ
    nya=にゃ nyi=にぃ nyu=にゅ nye=にぇ nyo=にょ
    hya=ひゃ hyi=ひぃ hyu=ひゅ hye=ひぇ hyo=ひょ
    mya=みゃ myi=みぃ myu=みゅ mye=みぇ myo=みょ
    rya=りゃ ryi=りぃ ryu=りゅ rye=りぇ ryo=りょ
    gya=ぎゃ gyi=ぎぃ gyu=ぎゅ gye=ぎぇ gyo=ぎょ
    zya=じゃ zyu=じゅ zye=じぇ zyo=じょ ja=じゃ ju=じゅ je=じぇ jo=じょ jya=じゃ jyu=じゅ jye=じぇ jyo=じょ
    dya=ぢゃ dyu=ぢゅ dye=ぢぇ dyo=ぢょ
    bya=びゃ byi=びぃ byu=びゅ bye=びぇ byo=びょ
    pya=ぴゃ pyi=ぴぃ pyu=ぴゅ pye=ぴぇ pyo=ぴょ
    tsa=つぁ tsi=つぃ tse=つぇ tso=つぉ
    thi=てぃ thu=てゅ dhi=でぃ dhu=でゅ twu=とぅ dwu=どぅ
    xa=ぁ xi=ぃ xu=ぅ xe=ぇ xo=ぉ xya=ゃ xyu=ゅ xyo=ょ lya=ゃ lyu=ゅ lyo=ょ xwa=ゎ lwa=ゎ
    xtu=っ ltu=っ xtsu=っ ltsu=っ xka=ゕ xke=ゖ
    n'=ん xn=ん`);
  const PUNCT = { '-': 'ー', ',': '、', '.': '。', '!': '！', '?': '？', '[': '「', ']': '」', '~': '〜', '/': '・' };
  // how long a key of T can be, and every prefix of a key (to know whether to wait for more letters)
  const PREFIX = new Set();
  for (const r of Object.keys(T)) for (let i = 1; i < r.length; i++) PREFIX.add(r.slice(0, i));
  PREFIX.add('nn'); // decided by the next letter (see settle)

  const isVowel = (c) => 'aiueo'.includes(c);
  const isLetter = (c) => /^[a-z']$/.test(c);

  // createComposer: input(ch) adds one typed character; back() removes the last one; reading() is the kana and the
  // pending letters; flush() makes a pending "n" ん (before converting or committing); reset(s) starts again from s
  function createComposer() {
    let kana = '';    // made so far
    let pending = ''; // letters not made into kana yet
    const typed = []; // each input, to take back one at a time: { kana, pending } before it

    // make as much of pending into kana as can be decided now
    function settle() {
      while (pending) {
        if (T[pending] !== undefined && !PREFIX.has(pending)) { kana += T[pending]; pending = ''; return; }
        if (PREFIX.has(pending)) return; // more letters may follow
        const c0 = pending[0], c1 = pending[1];
        if (pending.startsWith('nn')) {
          // "nn": ん, and the second n starts the next kana before a vowel (minna: みんな, konnichiha: こんにちは);
          // otherwise it is part of ん (honnyaku: ほんやく, kannkei: かんけい)
          kana += 'ん';
          pending = isVowel(pending[2]) ? pending.slice(1) : pending.slice(2);
          continue;
        }
        if (c0 === 'n' && !isVowel(c1) && c1 !== 'y') kana += 'ん'; // n before a consonant
        else if (c0 === c1 && !isVowel(c0)) kana += 'っ'; // a doubled consonant
        else kana += c0; // nothing starts this way: the letter stays as it is
        pending = pending.slice(1);
      }
    }

    function input(ch) {
      typed.push({ kana, pending });
      const c = ch.toLowerCase();
      if (isLetter(c)) {
        pending += c;
        settle();
        return;
      }
      flush();
      kana += PUNCT[c] !== undefined ? PUNCT[c] : ch;
    }

    function flush() {
      if (pending === 'n' || pending === 'nn') { kana += 'ん'; pending = ''; return; }
      if (pending) { kana += pending; pending = ''; }
    }

    function back() {
      const prev = typed.pop();
      if (prev) { kana = prev.kana; pending = prev.pending; return; }
      // after reset(): remove the last character
      const a = [...(kana + pending)];
      a.pop();
      kana = a.join('');
      pending = '';
    }

    // put: kana typed as they are (the 12-key layout, J2); pending letters are settled first
    function put(s) {
      typed.push({ kana, pending });
      flush();
      kana += s;
    }

    // changeLast: replaces the last kana by next(it) (the ゛゜小 key); false when there is none to change
    function changeLast(next) {
      if (pending) return false;
      const a = [...kana];
      const n = a.length ? next(a[a.length - 1]) : '';
      if (!n) return false;
      typed.push({ kana, pending });
      a[a.length - 1] = n;
      kana = a.join('');
      return true;
    }

    return {
      input,
      put,
      changeLast,
      back,
      flush,
      // "nn" is ん whatever follows (only whether the second n starts the next kana is open)
      reading: () => kana + (pending === 'nn' ? 'ん' : pending),
      empty: () => kana === '' && pending === '',
      reset(s) { kana = s || ''; pending = ''; typed.length = 0; },
    };
  }

  // ---- learned pairs (J3) ----
  // pairs: { "reading<TAB>text": count }, the pair used last at the end. Kept in localStorage by app.js, only while
  // learning is on. Only readings in hiragana (and ー) are learned: letters, digits and symbols are not.
  const PAIRS_MAX = 1000; // the least used are dropped first, the oldest of them before the others
  const PAIR_MAX_READING = 24;
  const PAIR_MAX_TEXT = 48;
  const pairOK = (r, t) => typeof r === 'string' && typeof t === 'string' && /^[\u3041-\u3096\u30fc]+$/.test(r) &&
    [...r].length <= PAIR_MAX_READING && t.length > 0 && t.length <= PAIR_MAX_TEXT && !/[\u0000-\u001f\u007f]/.test(t);

  function trimPairs(pairs) {
    const keys = Object.keys(pairs);
    if (keys.length <= PAIRS_MAX) return pairs;
    const drop = new Set(keys.slice(0, -1).sort((a, b) => pairs[a] - pairs[b]).slice(0, keys.length - PAIRS_MAX));
    const out = {};
    for (const k of keys) if (!drop.has(k)) out[k] = pairs[k];
    return out;
  }

  // learnPair: pairs with this one counted once more (a new object)
  function learnPair(pairs, reading, text) {
    const out = Object.assign({}, pairs);
    if (!pairOK(reading, text)) return out;
    const k = reading + '\t' + text;
    const n = Math.min(1e6, (out[k] || 0) + 1);
    delete out[k]; // to the end: the last used
    out[k] = n;
    return trimPairs(out);
  }

  // parsePairs reads what app.js stored (anything unexpected is left out)
  function parsePairs(text) {
    try {
      const o = JSON.parse(text || '{}');
      if (!o || typeof o !== 'object' || Array.isArray(o)) return {};
      const out = {};
      for (const [k, n] of Object.entries(o)) {
        const p = k.split('\t');
        if (p.length === 2 && pairOK(p[0], p[1]) && n >= 1) out[k] = Math.min(1e6, Math.floor(n));
      }
      return trimPairs(out);
    } catch (_) {
      return {};
    }
  }

  // the texts learned for a reading, the most used first, of those used as often the last used first
  function learnedTexts(pairs, reading) {
    const start = reading + '\t';
    return Object.keys(pairs).filter((k) => k.startsWith(start)).reverse().sort((a, b) => pairs[b] - pairs[a])
      .map((k) => k.slice(start.length));
  }

  // rankPairs puts the learned texts first: those for all the characters the candidates are for (the reading, or its
  // first split characters) before everything else, and those for the first phrase (its end: auto) before the other
  // candidates that cover only a part. cands: [{ t, n }]; at most max are returned
  function rankPairs(cands, reading, pairs, split, auto, max) {
    const a = [...reading];
    const all = split || a.length;
    const same = (x, y) => x.t === y.t && x.n === y.n;
    const head = learnedTexts(pairs, a.slice(0, all).join('')).map((t) => ({ t, n: all }));
    const part = !split && auto > 0 && auto < a.length
      ? learnedTexts(pairs, a.slice(0, auto).join('')).map((t) => ({ t, n: auto })) : [];
    const rest = cands.filter((c) => !head.some((h) => same(h, c)) && !part.some((p) => same(p, c)));
    const i = rest.findIndex((c) => c.n < all);
    const at = i < 0 ? rest.length : i;
    return [...head, ...rest.slice(0, at), ...part, ...rest.slice(at)].slice(0, max);
  }

  // readingView: the reading as the strip shows it, at most about ten characters: its end when it is long; with the
  // first phrase moved (split), both sides of its end, marked with |
  function readingView(reading, split) {
    const a = [...reading];
    if (!split) return a.length > 10 ? '\u2026' + a.slice(-9).join('') : reading;
    let head = a.slice(0, split), tail = a.slice(split);
    if (a.length > 10) {
      const room = Math.max(6, 10 - tail.length);
      if (head.length > room) head = ['\u2026', ...head.slice(-(room - 1))];
      const left = Math.max(1, 10 - head.length);
      if (tail.length > left) tail = [...tail.slice(0, left), '\u2026'];
    }
    return head.join('') + '|' + tail.join('');
  }

  const api = { createComposer, TABLE: T, PAIRS_MAX, learnPair, parsePairs, learnedTexts, rankPairs, readingView };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Romaji = api;
})(typeof window !== 'undefined' ? window : this);
