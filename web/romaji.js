// Romaji to kana for the own keyboard's Japanese input (J1, 2026-12-22). window.Y2Romaji (and module.exports for the
// unit tests). The composer keeps the kana made so far and the letters not yet made into kana ("k" of "ka").
//   nn, n' and n before a consonant: ん; a doubled consonant (kk, tt, ...): っ; xtu / ltu: っ; x or l before a vowel
//   or ya/yu/yo/wa: the small kana; "-": ー; "," and ".": 、。; other characters stay as they are.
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

  const api = { createComposer, TABLE: T };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Y2Romaji = api;
})(typeof window !== 'undefined' ? window : this);
